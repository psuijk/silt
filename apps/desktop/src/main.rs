// silt-desktop — the Dioxus desktop shell (native Rust UI in a wry webview) talking
// to `silt serve`'s HTTP API. The engine is Go; this is a pure client.
//
//   api    — typed HTTP client (fetch/POST)
//   state  — shared run state (updating set + refresh tick) + the SSE consumer
//   tree   — the raw/ folder-tree model + components
//   ui     — the view components
//   styles — the stylesheet
use dioxus::desktop::tao::platform::macos::WindowBuilderExtMacOS;
use dioxus::desktop::tao::window::Theme;
use dioxus::desktop::{Config, WindowBuilder};
use dioxus::prelude::*;
use std::collections::HashSet;
use std::net::{SocketAddr, TcpStream};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicI32, Ordering};
use std::time::{Duration, Instant};

mod api;
mod state;
mod styles;
mod tree;
mod ui;

fn main() {
    // Start the Go engine as a sidecar so a single `cargo run` brings up the whole app.
    spawn_backend();
    wait_ready(Duration::from_secs(20));

    // Seamless titlebar (like Claude/VS Code): no separate bar — the traffic-light
    // buttons float over our content, which extends full-height. Dark theme so the window
    // chrome matches our dark UI; title set to "silt" for the app menu / cmd-tab but
    // hidden from the (now transparent) titlebar.
    let window = WindowBuilder::new()
        .with_title("silt")
        .with_theme(Some(Theme::Dark))
        .with_titlebar_transparent(true)
        .with_fullsize_content_view(true)
        .with_title_hidden(true);
    dioxus::LaunchBuilder::desktop()
        .with_cfg(Config::new().with_window(window))
        .launch(App);
}

// engine_pid holds the sidecar's PID (0 = none) so the atexit hook can reap it. A
// static is required because `dioxus::launch` is `-> !` and tears the process down via
// `std::process::exit`, so a normal Drop guard would never run — but C `atexit` hooks
// DO run on `exit()`, and they can only reach the PID through global state.
static ENGINE_PID: AtomicI32 = AtomicI32::new(0);

// reap_engine is the atexit hook: SIGTERM the sidecar so closing the window doesn't
// leave the engine holding :8080. SIGTERM (not SIGKILL) lets the Go server run its
// graceful-shutdown path. extern "C" + no captures because atexit calls it as a C fn.
extern "C" fn reap_engine() {
    let pid = ENGINE_PID.load(Ordering::SeqCst);
    if pid > 0 {
        #[cfg(unix)]
        unsafe {
            libc::kill(pid, libc::SIGTERM);
        }
    }
}

// addr is the engine's HTTP address — kept in sync with api::SILT_API (localhost:8080).
fn addr() -> SocketAddr {
    "127.0.0.1:8080".parse().expect("valid socket addr")
}

// serving reports whether something already answers on the engine's port.
fn serving() -> bool {
    TcpStream::connect_timeout(&addr(), Duration::from_millis(200)).is_ok()
}

// spawn_backend builds + launches the Go engine and registers the atexit reaper so the
// child dies with the app. If a server is already up (one started by hand, or an orphan
// from a previous run) it attaches to that instead of spawning a duplicate that couldn't
// bind — and does NOT register the reaper, since we don't own that process. Any failure
// (no Go toolchain, build error) is non-fatal: it logs, and the UI surfaces the
// connection error just as it would if the backend were down.
fn spawn_backend() {
    if serving() {
        eprintln!("silt-desktop: :8080 already serving — attaching to it, not spawning");
        return;
    }
    // The repo root, resolved at build time so it doesn't depend on the launch cwd — the
    // engine runs here so its silt.db / .env are stable across launches.
    let repo_root = Path::new(env!("CARGO_MANIFEST_DIR")).join("../..");

    // Prefer an engine binary bundled next to this executable (the .app case): it needs
    // neither `go` nor a terminal's PATH, so launching from the Dock works. Otherwise
    // build from source via `go` (the `cargo run` dev path).
    let bin = match bundled_engine() {
        Some(b) => b,
        None => match build_engine(&repo_root) {
            Some(b) => b,
            None => return,
        },
    };

    // Run the binary directly — NOT `go run`, whose grandchild server would survive a
    // kill of the wrapper. One child = the server, so the reaper's kill lands.
    match Command::new(&bin).current_dir(&repo_root).spawn() {
        Ok(child) => {
            ENGINE_PID.store(child.id() as i32, Ordering::SeqCst);
            unsafe { libc::atexit(reap_engine) };
            eprintln!("silt-desktop: started silt engine (pid {})", child.id());
        }
        Err(e) => eprintln!("silt-desktop: spawn engine: {e}"),
    }
}

// bundled_engine returns a pre-built engine binary shipped next to this executable
// (silt.app/Contents/MacOS/silt-engine), if present.
fn bundled_engine() -> Option<PathBuf> {
    let sib = std::env::current_exe().ok()?.parent()?.join("silt-engine");
    sib.exists().then_some(sib)
}

// build_engine builds the Go engine from source into a temp path — the `cargo run` dev
// path. Returns None (after logging) if `go` isn't available or the build fails.
fn build_engine(repo_root: &Path) -> Option<PathBuf> {
    let bin = std::env::temp_dir().join("silt-serve");
    eprintln!("silt-desktop: building silt engine…");
    let built = Command::new("go")
        .args(["build", "-o"])
        .arg(&bin)
        .arg("./cmd/silt")
        .current_dir(repo_root)
        .status();
    match built {
        Ok(s) if s.success() => Some(bin),
        _ => {
            eprintln!("silt-desktop: `go build` failed — start `silt serve` manually");
            None
        }
    }
}

// wait_ready blocks until the engine answers on its port (or the timeout elapses), so
// the first data fetch after launch succeeds rather than racing a still-booting server.
fn wait_ready(timeout: Duration) {
    let deadline = Instant::now() + timeout;
    while Instant::now() < deadline {
        if serving() {
            return;
        }
        std::thread::sleep(Duration::from_millis(150));
    }
    eprintln!(
        "silt-desktop: engine not ready after {timeout:?} — the UI may show a connection error"
    );
}

// Route is the app's top-level view. State-based nav (a URL router can come later).
#[derive(Clone, PartialEq)]
enum Route {
    Projects,
    Integrations,
    Project(String),
}

#[component]
fn App() -> Element {
    // Run state, shared via context and driven by the SSE consumer.
    let updating = use_context_provider(|| Signal::new(HashSet::<String>::new()));
    let refresh = use_context_provider(|| Signal::new(0u32));
    state::use_events(updating, refresh);

    let mut route = use_signal(|| Route::Projects);

    rsx! {
        style { dangerous_inner_html: styles::CSS }
        div { class: "app",
            // The header doubles as the window drag handle (there's no native titlebar):
            // mousedown on empty header space starts a window drag; the clickable bits
            // stop propagation so they act as buttons, not drag starts.
            header { class: "brand",
                onmousedown: move |_| dioxus::desktop::window().drag(),
                div {
                    class: "brand-left",
                    onmousedown: move |e| e.stop_propagation(),
                    onclick: move |_| route.set(Route::Projects),
                    div { class: "wordmark", "silt" }
                    div { class: "tagline", "knowledge engine" }
                }
                button {
                    class: "nav-link",
                    onmousedown: move |e| e.stop_propagation(),
                    onclick: move |_| route.set(Route::Integrations),
                    "Integrations"
                }
            }
            match route() {
                Route::Projects => rsx! {
                    ui::ProjectsList { on_select: move |id| route.set(Route::Project(id)) }
                },
                Route::Integrations => rsx! { ui::IntegrationsView {} },
                Route::Project(id) => rsx! {
                    ui::ProjectView { id, on_back: move |_| route.set(Route::Projects) }
                },
            }
        }
    }
}
