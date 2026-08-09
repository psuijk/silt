//! View components: the projects list, a project's document tree, the update control
//! (last-updated + Update button + live status), and the new-source form.
use crate::api::{self, Project, SourceOutcome};
use crate::state::{Refresh, Updating};
use crate::tree::{build_tree, doc_count, is_single_doc, FileRow, Folder};
use dioxus::prelude::*;
use std::collections::HashMap;

#[component]
pub fn ProjectsList(on_select: EventHandler<String>) -> Element {
    let mut refresh = use_context::<Refresh>();
    let mut show_form = use_signal(|| false);
    let mut prompt_copied = use_signal(|| false); // "Copy agent prompt" feedback
    let mut mcp_copied = use_signal(|| false); // "Copy MCP config" feedback
    let projects = use_resource(move || {
        let _ = refresh(); // re-fetch when a run finishes
        async move { api::projects().await }
    });

    rsx! {
        div { class: "list-head",
            div { class: "section-label", "projects" }
            div { class: "list-head-actions",
                // The MCP config + agent prompt are the same for every project (silt's
                // agent-facing contract, not project config), so they're one-time,
                // home-screen actions — not per-project. The .mcp.json snippet points a
                // client (e.g. Claude Code) at silt's server; the prompt teaches the
                // workflow. Each vault's silt.md supplies the per-project id.
                button {
                    class: "btn-ghost",
                    title: "Copy the .mcp.json snippet that connects your agent to silt's MCP server",
                    onclick: move |_| {
                        let _ = copy_to_clipboard(MCP_CONFIG);
                        mcp_copied.set(true);
                    },
                    if mcp_copied() { "Copied ✓" } else { "Copy MCP config" }
                }
                button {
                    class: "btn-ghost",
                    title: "Copy the prompt that teaches your wiki agent how to work with silt",
                    onclick: move |_| {
                        let _ = copy_to_clipboard(AGENT_PROMPT);
                        prompt_copied.set(true);
                    },
                    if prompt_copied() { "Copied ✓" } else { "Copy agent prompt" }
                }
                button { class: "btn-ghost", onclick: move |_| show_form.set(!show_form()), "+ New project" }
            }
        }
        if show_form() {
            NewProjectForm {
                on_created: move |_| {
                    show_form.set(false);
                    refresh.set(refresh() + 1); // reflect the new project
                },
                on_cancel: move |_| show_form.set(false),
            }
        }
        match &*projects.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(list)) if list.is_empty() => rsx! {
                StatusMsg { kind: "empty", text: "No projects registered yet." }
            },
            Some(Ok(list)) => rsx! {
                section { class: "list",
                    for p in list.iter() {
                        ProjectCard { key: "{p.id}", project: p.clone(), on_select }
                    }
                }
            },
        }
    }
}

// IntegrationsView is the global integrations screen: connect an account (OAuth) so its
// source type becomes usable. Connecting opens the system browser for consent (the
// backend drives it) and this row stays in a "connecting" state until it returns.
#[component]
pub fn IntegrationsView() -> Element {
    let mut tick = use_signal(|| 0u32);
    let conns = use_resource(move || {
        let _ = tick();
        async move { api::connections().await }
    });

    rsx! {
        h2 { class: "view-title", "Integrations" }
        div { class: "section-label", "connect an account to enable its source type" }
        match &*conns.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(list)) if list.is_empty() => rsx! {
                StatusMsg { kind: "empty", text: "No integrations available." }
            },
            Some(Ok(list)) => rsx! {
                section { class: "list",
                    for c in list.iter() {
                        IntegrationRow { key: "{c.provider}", conn: c.clone(), on_changed: move |_| tick.set(tick() + 1) }
                    }
                }
            },
        }
    }
}

// provider_label maps a provider key to a human name for the UI.
fn provider_label(p: &str) -> &str {
    match p {
        "gdoc" => "Google Docs",
        "readai" => "Read.ai",
        other => other,
    }
}

// open_url opens a URL in the user's default browser (system LaunchServices handler), so
// OAuth consent lands in their real logged-in browser session.
//
// It invokes the opener by ABSOLUTE PATH on purpose: silt is often launched from a
// terminal/manager (e.g. cmux) that shims `open` into PATH to capture URLs into its own
// pane. A bare `Command::new("open")` would hit that shim; `/usr/bin/open` bypasses it
// and goes straight to the OS default browser.
fn open_url(u: &str) -> std::io::Result<()> {
    #[cfg(target_os = "macos")]
    {
        std::process::Command::new("/usr/bin/open")
            .arg(u)
            .spawn()
            .map(|_| ())
    }
    #[cfg(target_os = "windows")]
    {
        std::process::Command::new("rundll32")
            .args(["url.dll,FileProtocolHandler", u])
            .spawn()
            .map(|_| ())
    }
    #[cfg(all(unix, not(target_os = "macos")))]
    {
        std::process::Command::new("/usr/bin/xdg-open")
            .arg(u)
            .spawn()
            .map(|_| ())
    }
}

// copy_to_clipboard copies text to the system clipboard (macOS pbcopy). Best-effort.
fn copy_to_clipboard(text: &str) -> std::io::Result<()> {
    #[cfg(target_os = "macos")]
    {
        use std::io::Write;
        let mut child = std::process::Command::new("/usr/bin/pbcopy")
            .stdin(std::process::Stdio::piped())
            .spawn()?;
        if let Some(mut stdin) = child.stdin.take() {
            stdin.write_all(text.as_bytes())?;
        }
        child.wait().map(|_| ())
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = text;
        Err(std::io::Error::new(
            std::io::ErrorKind::Unsupported,
            "clipboard unsupported",
        ))
    }
}

// AGENT_PROMPT is the block a user pastes into their wiki agent's prompt so it knows how
// to work with silt through its MCP tools. Keep it in lockstep with the tool names in
// internal/server/mcp.go and the matching block in README.md.
pub const AGENT_PROMPT: &str = "You maintain a wiki with the help of \"silt\", which keeps a project's raw source material\ncurrent and tracks what has changed since you last ingested it.\n\nsilt exposes these MCP tools — call them with the project id from the vault's silt.md:\n- silt_status(project): cheap check — how many `raw/` files are pending (new/changed since\n  your last ingestion) and the latest source date. Call it when you start working here.\n- silt_get_payload(project): the list of those pending files plus an ingestion \"mark\". The\n  list is POINTERS, not content — open each path and read the file yourself.\n- silt_ack_ingested(project, mark): call AFTER merging, passing the mark from the payload.\n  This is what stops those items from reappearing next time.\n- silt_update(project): pull fresh source material into `raw/` now (does not ingest).\n\nWorkflow: when you start, call silt_status. If the sources look stale you may silt_update\nfirst. To ingest: silt_get_payload → open each listed file → merge what's new into `wiki/`\n→ silt_ack_ingested with the mark. A file's ABSENCE from a payload means \"already\nintegrated\", never \"deleted\".\n\nBoundaries: silt owns `raw/` — never edit it. You write `wiki/`.";

// MCP_CONFIG is the .mcp.json snippet that points an MCP client (e.g. Claude Code) at
// silt's local server. Kept in lockstep with the /mcp mount and the engine's listen addr.
pub const MCP_CONFIG: &str = r#"{
  "mcpServers": {
    "silt": {
      "type": "http",
      "url": "http://localhost:8080/mcp"
    }
  }
}"#;

// ConnectResult is the outcome of polling a connect through to a terminal state.
enum ConnectResult {
    Connected,
    Failed(String),
    TimedOut,
}

// poll_connected polls /connections until the provider reports connected or a terminal
// failure (an error with no connect still in flight), or a ~3-minute deadline elapses
// (matching the backend's connect timeout).
async fn poll_connected(provider: &str) -> ConnectResult {
    for _ in 0..120 {
        tokio::time::sleep(std::time::Duration::from_millis(1500)).await;
        if let Ok(list) = api::connections().await {
            if let Some(c) = list.iter().find(|c| c.provider == provider) {
                if c.connected {
                    return ConnectResult::Connected;
                }
                if !c.connecting && !c.error.is_empty() {
                    return ConnectResult::Failed(c.error.clone());
                }
            }
        }
    }
    ConnectResult::TimedOut
}

#[component]
fn IntegrationRow(conn: api::Connection, on_changed: EventHandler<()>) -> Element {
    let mut connecting = use_signal(|| false);
    let mut error = use_signal(String::new);
    let mut auth_url = use_signal(String::new); // shown while connecting so the user can pick the browser
    let mut show_link = use_signal(|| false); // the URL is collapsed by default
    let mut copied = use_signal(|| false);
    let mut show_disc = use_signal(|| false); // disconnect confirmation
    let provider = conn.provider.clone();

    rsx! {
        div { class: "card",
            div { class: "card-main",
                div { class: "card-titleline",
                    span { class: "card-title", "{provider_label(&conn.provider)}" }
                    if conn.connected {
                        span { class: "status-inline", "connected" }
                    }
                }
                if !error().is_empty() {
                    div { class: "card-sub", style: "color: var(--danger)", "{error}" }
                }
                // While connecting, offer the consent URL (collapsed) so it can be opened
                // manually if the auto-opened tab didn't appear or went to the wrong browser.
                if connecting() && !auth_url().is_empty() {
                    div { class: "authlink",
                        button {
                            class: "authlink-toggle",
                            onclick: move |_| show_link.set(!show_link()),
                            if show_link() { "▾ hide link" } else { "▸ a browser tab didn't open?" }
                        }
                        if show_link() {
                            div { class: "authlink-hint", "Paste this into your browser to finish connecting if a tab didn't open automatically:" }
                            div { class: "authlink-row",
                                div { class: "authlink-url mono", "{auth_url}" }
                                button {
                                    class: "btn-ghost authlink-copy",
                                    onclick: move |_| {
                                        let _ = copy_to_clipboard(&auth_url());
                                        copied.set(true);
                                    },
                                    if copied() { "Copied ✓" } else { "Copy" }
                                }
                            }
                        }
                    }
                }
            }
            div { class: "card-right",
                if conn.connected {
                    span { class: "pill-ok", "✓ connected" }
                    button {
                        class: "btn-ghost",
                        onclick: move |_| show_disc.set(true),
                        "Disconnect"
                    }
                } else if connecting() {
                    span { class: "pill-updating", span { class: "spinner" } "connecting" }
                } else {
                    button {
                        class: "btn-update",
                        onclick: {
                            let p = provider.clone();
                            move |_| {
                                let p = p.clone();
                                connecting.set(true);
                                error.set(String::new());
                                auth_url.set(String::new());
                                show_link.set(false);
                                copied.set(false);
                                spawn(async move {
                                    match api::connect(p.clone()).await {
                                        Ok(url) => {
                                            auth_url.set(url.clone()); // surface it for manual open
                                            // Attempt auto-open; if it lands in the wrong browser the
                                            // link above lets the user open it where they're signed in.
                                            let _ = open_url(&url);
                                            match poll_connected(&p).await {
                                                ConnectResult::Connected => on_changed.call(()),
                                                ConnectResult::Failed(e) => error.set(e),
                                                ConnectResult::TimedOut => {
                                                    if error().is_empty() {
                                                        error.set("timed out waiting for authorization".into());
                                                    }
                                                }
                                            }
                                        }
                                        Err(e) => error.set(e),
                                    }
                                    connecting.set(false);
                                    auth_url.set(String::new());
                                });
                            }
                        },
                        "Connect"
                    }
                }
            }
        }

        if show_disc() {
            ConfirmModal {
                message: format!("Disconnect {}? You'll need to reconnect (re-authorize in your browser) to sync it again.", provider_label(&conn.provider)),
                confirm_label: "Disconnect".to_string(),
                on_cancel: move |_| show_disc.set(false),
                on_confirm: {
                    let p = provider.clone();
                    move |_| {
                        show_disc.set(false);
                        let p = p.clone();
                        spawn(async move {
                            let _ = api::disconnect(p).await;
                            on_changed.call(());
                        });
                    }
                },
            }
        }
    }
}

#[component]
fn ProjectCard(project: Project, on_select: EventHandler<String>) -> Element {
    let mut refresh = use_context::<Refresh>();
    let mut show_confirm = use_signal(|| false);
    let id = project.id.clone();
    rsx! {
        div { class: "card", onclick: move |_| on_select.call(id.clone()),
            div { class: "card-main",
                div { class: "card-titleline",
                    span { class: "card-title", "{project.id}" }
                    ProjectStatus { id: project.id.clone(), updated_at: project.updated_at.clone() }
                }
                div { class: "card-sub mono", "{project.vault_path}" }
            }
            div { class: "card-right",
                UpdateButton { id: project.id.clone() }
                button {
                    class: "icon-x",
                    onclick: move |evt: Event<MouseData>| { evt.stop_propagation(); show_confirm.set(true); },
                    "✕"
                }
                div { class: "chevron", "›" }
            }
        }
        if show_confirm() {
            ConfirmModal {
                message: format!("Delete project \"{}\"? silt forgets it (config, index, history); the vault's raw/ files on disk are kept.", project.id),
                confirm_label: "Delete project".to_string(),
                on_cancel: move |_| show_confirm.set(false),
                on_confirm: {
                    let pid = project.id.clone();
                    move |_| {
                        show_confirm.set(false);
                        let pid = pid.clone();
                        spawn(async move {
                            let _ = api::delete_project(pid).await;
                            refresh.set(refresh() + 1);
                        });
                    }
                },
            }
        }
    }
}

#[component]
pub fn ProjectView(id: String, on_back: EventHandler<()>) -> Element {
    let mut refresh = use_context::<Refresh>();
    let mut show_form = use_signal(|| false);
    let mut show_payload = use_signal(|| false);
    let mut wire_status = use_signal(String::new); // "Wire MCP" result line (empty = hidden)
    let mut pending_delete = use_signal(|| Option::<String>::None); // source key awaiting delete-confirm

    let did = id.clone();
    let detail = use_resource(move || {
        let _ = refresh();
        let did = did.clone();
        async move { api::project(did).await }
    });
    let aid = id.clone();
    let artifacts = use_resource(move || {
        let _ = refresh();
        let aid = aid.clone();
        async move { api::artifacts(aid).await }
    });

    let (updated_at, sources) = match &*detail.read_unchecked() {
        Some(Ok(d)) => (d.updated_at.clone(), d.sources.clone()),
        _ => (String::new(), Vec::new()),
    };
    let dests: Vec<String> = sources.iter().map(|s| s.dest.clone()).collect();

    // Per-dest-folder decorations for the tree: (type pill, uninitialized, delete key).
    // A many-doc source contributes its type pill + delete key to its folder; any
    // never-synced source marks its folder "uninitialized". (Single-doc sources put both
    // pill and ✕ on the file row instead.)
    let mut folder_info: HashMap<String, (Option<String>, bool, Option<String>)> = HashMap::new();
    for s in &sources {
        let e = folder_info
            .entry(s.dest.clone())
            .or_insert((None, false, None));
        if !is_single_doc(&s.kind) {
            e.0 = Some(s.kind.clone());
            e.2 = Some(s.key.clone());
        }
        if !s.synced {
            e.1 = true;
        }
    }

    rsx! {
        button { class: "back", onclick: move |_| on_back.call(()),
            span { class: "back-arrow", "←" }
            "projects"
        }
        div { class: "detail-head",
            div { class: "detail-titleline",
                h2 { class: "view-title", "{id}" }
                ProjectStatus { id: id.clone(), updated_at }
            }
            div { class: "detail-actions",
                button { class: "btn-ghost", onclick: move |_| show_form.set(!show_form()), "+ New source" }
                button { class: "btn-ghost", onclick: move |_| show_payload.set(true), "Payload" }
                button {
                    class: "btn-ghost",
                    title: "Add silt to this vault's .mcp.json so your agent can reach it",
                    onclick: {
                        let id = id.clone();
                        move |_| {
                            let id = id.clone();
                            wire_status.set("Wiring…".to_string());
                            spawn(async move {
                                match api::wire_mcp(id).await {
                                    Ok(_) => wire_status.set("✓ silt is wired into this vault's .mcp.json".to_string()),
                                    Err(_) => wire_status.set(
                                        "⚠ Couldn't edit .mcp.json automatically — use Copy MCP config and paste it into the vault's .mcp.json".to_string(),
                                    ),
                                }
                            });
                        }
                    },
                    "Wire MCP"
                }
                UpdateButton { id: id.clone() }
            }
        }
        if !wire_status().is_empty() {
            div { class: "wire-status", "{wire_status}" }
        }

        if show_form() {
            NewSourceForm {
                id: id.clone(),
                on_created: move |_| {
                    show_form.set(false);
                    refresh.set(refresh() + 1); // reflect the new source
                },
                on_cancel: move |_| show_form.set(false),
            }
        }

        RunLog { id: id.clone() }

        match &*artifacts.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(list)) => {
                let root = build_tree(list, &dests);
                rsx! {
                    div { class: "section-label", "documents · {doc_count(&root)}" }
                    div { class: "tree",
                        for (name, child) in root.folders.iter() {
                            Folder {
                                key: "{name}",
                                name: name.clone(),
                                node: child.clone(),
                                pill: folder_info.get(name).and_then(|(p, _, _)| p.clone()),
                                uninit: folder_info.get(name).map(|(_, u, _)| *u).unwrap_or(false),
                                delete_key: folder_info.get(name).and_then(|(_, _, k)| k.clone()),
                                on_delete_source: move |key| pending_delete.set(Some(key)),
                            }
                        }
                        for f in root.files.iter() {
                            FileRow { key: "{f.name}", file: f.clone(), on_delete_source: move |key| pending_delete.set(Some(key)) }
                        }
                    }
                }
            }
        }

        if show_payload() {
            PayloadModal { id: id.clone(), on_close: move |_| show_payload.set(false) }
        }

        if let Some(key) = pending_delete() {
            ConfirmModal {
                message: format!("Delete source \"{key}\"? Its index is removed and it won't sync again; raw/ files already on disk are kept."),
                confirm_label: "Delete source".to_string(),
                on_cancel: move |_| pending_delete.set(None),
                on_confirm: {
                    let pid = id.clone();
                    move |_| {
                        pending_delete.set(None);
                        let (pid, k) = (pid.clone(), key.clone());
                        spawn(async move {
                            let _ = api::delete_source(pid, k).await;
                            refresh.set(refresh() + 1);
                        });
                    }
                },
            }
        }
    }
}

// ConfirmModal is a reusable destructive-action confirmation overlay.
#[component]
fn ConfirmModal(
    message: String,
    confirm_label: String,
    on_confirm: EventHandler<()>,
    on_cancel: EventHandler<()>,
) -> Element {
    rsx! {
        div { class: "modal-overlay", onclick: move |_| on_cancel.call(()),
            div { class: "modal confirm-modal", onclick: move |e: Event<MouseData>| e.stop_propagation(),
                div { class: "confirm-msg", "{message}" }
                div { class: "confirm-actions",
                    button { class: "btn-ghost", onclick: move |_| on_cancel.call(()), "Cancel" }
                    button { class: "btn-danger", onclick: move |_| on_confirm.call(()), "{confirm_label}" }
                }
            }
        }
    }
}

// PayloadModal shows the composed manifest — the pointer list the LLM would sync (the
// delta since last ingestion). Read-only; opening it doesn't advance the watermark.
#[component]
fn PayloadModal(id: String, on_close: EventHandler<()>) -> Element {
    let pid = id.clone();
    let payload = use_resource(move || {
        let pid = pid.clone();
        async move { api::payload(pid).await }
    });
    let mut copied = use_signal(|| false);
    rsx! {
        div { class: "modal-overlay", onclick: move |_| on_close.call(()),
            div { class: "modal", onclick: move |e: Event<MouseData>| e.stop_propagation(),
                div { class: "modal-head",
                    div { class: "modal-title", "payload — what the LLM would sync" }
                    div { class: "modal-head-actions",
                        // Copy the manifest so it can be pasted straight to the wiki agent.
                        // Enabled only once loaded to a non-empty payload.
                        if let Some(Ok(text)) = &*payload.read_unchecked() {
                            if !text.trim().is_empty() {
                                button {
                                    class: "btn-ghost",
                                    onclick: move |_| {
                                        if let Some(Ok(t)) = &*payload.read_unchecked() {
                                            let _ = copy_to_clipboard(t);
                                            copied.set(true);
                                        }
                                    },
                                    if copied() { "Copied ✓" } else { "Copy" }
                                }
                            }
                        }
                        button { class: "modal-close", onclick: move |_| on_close.call(()), "✕" }
                    }
                }
                match &*payload.read_unchecked() {
                    None => rsx! { p { class: "muted", "Loading…" } },
                    Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
                    Some(Ok(text)) if text.trim().is_empty() => rsx! {
                        StatusMsg { kind: "empty", text: "Nothing new to sync." }
                    },
                    Some(Ok(text)) => rsx! {
                        pre { class: "modal-payload mono", "{text}" }
                    },
                }
            }
        }
    }
}

// RunLog shows the most recent run's per-source outcome for a project (counts + any
// errors), so a run that pulled nothing tells you why instead of just showing an empty
// tree. It reads from run history (via the API) and re-fetches on the refresh tick, so
// it reflects the just-finished run and survives an app restart.
#[component]
fn RunLog(id: String) -> Element {
    let refresh = use_context::<Refresh>();
    let rid = id.clone();
    let last = use_resource(move || {
        let _ = refresh();
        let rid = rid.clone();
        async move { api::last_run(rid).await }
    });
    match &*last.read_unchecked() {
        Some(Ok(rows)) if !rows.is_empty() => rsx! {
            div { class: "section-label", "last run" }
            div { class: "runlog",
                for o in rows.iter() {
                    RunOutcomeRow { key: "{o.source}", outcome: o.clone() }
                }
            }
        },
        _ => rsx! {},
    }
}

#[component]
fn RunOutcomeRow(outcome: SourceOutcome) -> Element {
    let ok = outcome.errors.is_empty() && outcome.failed == 0;
    rsx! {
        div { class: "runrow",
            span { class: if ok { "run-dot ok" } else { "run-dot err" } }
            div { class: "file-main",
                div { class: "file-title",
                    "{outcome.source} — wrote {outcome.written}, pulled {outcome.pulled}"
                    if outcome.failed > 0 {
                        ", {outcome.failed} failed"
                    }
                }
                for e in outcome.errors.iter() {
                    div { class: "run-err", "{e}" }
                }
            }
        }
    }
}

// ProjectStatus is the inline status beside a project name: a live "updating" pill, or
// the last-updated date.
#[component]
fn ProjectStatus(id: String, updated_at: String) -> Element {
    let updating = use_context::<Updating>();
    let is_updating = updating.read().contains(&id);
    rsx! {
        if is_updating {
            span { class: "pill-updating", span { class: "spinner" } "updating" }
        } else if !updated_at.is_empty() {
            span { class: "status-inline", "updated {updated_at}" }
        } else {
            span { class: "status-inline muted", "never run" }
        }
    }
}

// UpdateButton triggers a run (disabled while one is in flight).
#[component]
fn UpdateButton(id: String) -> Element {
    let mut updating = use_context::<Updating>();
    let is_updating = updating.read().contains(&id);
    let pid = id.clone();
    rsx! {
        button {
            class: "btn-update",
            disabled: is_updating,
            onclick: move |evt| {
                evt.stop_propagation(); // don't navigate into the card
                let p = pid.clone();
                updating.write().insert(p.clone()); // optimistic: flip now
                spawn(async move { api::trigger_update(p).await });
            },
            "Update"
        }
    }
}

// NewProjectForm creates a project from an id + a vault directory. The vault is chosen
// with the native folder picker (so the path is guaranteed to exist), though it can be
// edited by hand. On success the list refreshes and the project appears.
#[component]
fn NewProjectForm(on_created: EventHandler<()>, on_cancel: EventHandler<()>) -> Element {
    let id = use_signal(String::new);
    let mut vault = use_signal(String::new);
    let mut error = use_signal(String::new);

    let create = move |_| {
        if id().trim().is_empty() || vault().trim().is_empty() {
            error.set("project id and vault folder are required".into());
            return;
        }
        let (i, v) = (id(), vault());
        let mut error = error;
        spawn(async move {
            match api::create_project(i, v).await {
                Ok(()) => on_created.call(()),
                Err(e) => error.set(e),
            }
        });
    };

    rsx! {
        div { class: "form",
            div { class: "form-title", "New project" }
            Field { label: "project id", placeholder: "enter a project name", value: id }
            div { class: "form-row",
                label { class: "form-label", "vault folder" }
                input {
                    class: "input",
                    placeholder: "/path/to/vault",
                    value: "{vault}",
                    oninput: move |e| vault.set(e.value()),
                }
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_folder().await {
                                vault.set(h.path().display().to_string());
                            }
                        });
                    },
                    "Choose…"
                }
            }
            if !error().is_empty() {
                div { class: "form-error", "{error}" }
            }
            div { class: "form-actions",
                button { class: "btn-ghost", onclick: move |_| on_cancel.call(()), "Cancel" }
                button { class: "btn-update", onclick: create, "Create" }
            }
        }
    }
}

#[component]
fn NewSourceForm(id: String, on_created: EventHandler<()>, on_cancel: EventHandler<()>) -> Element {
    let dest = use_signal(String::new);
    let mut typ = use_signal(|| "local".to_string()); // always-available default; others gated by connection
    let folder = use_signal(String::new); // readai
    let since = use_signal(String::new); // readai
    let doc_id = use_signal(String::new); // gdoc
    let glob = use_signal(String::new); // local
    let mut error = use_signal(String::new);

    // Only offer source types whose integration is connected (plus local, which needs
    // none). connected = the provider keys the manager reports as connected.
    let conns = use_resource(|| async move { api::connections().await });
    let connected: Vec<String> = match &*conns.read_unchecked() {
        Some(Ok(list)) => list
            .iter()
            .filter(|c| c.connected)
            .map(|c| c.provider.clone())
            .collect(),
        _ => Vec::new(),
    };
    let has_gdoc = connected.iter().any(|p| p == "gdoc");
    let has_readai = connected.iter().any(|p| p == "readai");

    let create = move |_| {
        if dest().trim().is_empty() {
            error.set("vault folder is required".into());
            return;
        }
        // collect the connector-specific config from the fields shown for this type.
        let mut config = HashMap::new();
        let mut put = |k: &str, v: String| {
            if !v.trim().is_empty() {
                config.insert(k.to_string(), v);
            }
        };
        match typ().as_str() {
            "readai" => {
                put("folder", folder());
                put("since", since());
            }
            "gdoc" => put("doc_id", doc_id()),
            "local" => put("glob", glob()),
            _ => {}
        }
        let (i, d, t) = (id.clone(), dest(), typ());
        let mut error = error;
        spawn(async move {
            match api::add_source(i, d, t, config).await {
                Ok(()) => on_created.call(()),
                Err(e) => error.set(e),
            }
        });
    };

    rsx! {
        div { class: "form",
            div { class: "form-title", "New source" }
            Field { label: "vault folder", placeholder: "enter folder name", value: dest }
            div { class: "form-row",
                label { class: "form-label", "type" }
                select { class: "input", value: "{typ}", onchange: move |e| typ.set(e.value()),
                    option { value: "local", "local — files on disk" }
                    if has_gdoc {
                        option { value: "gdoc", "gdoc — Google Doc" }
                    }
                    if has_readai {
                        option { value: "readai", "readai — Read.ai transcripts" }
                    }
                }
            }
            match typ().as_str() {
                "gdoc" => rsx! { Field { label: "doc link", placeholder: "paste the Google Doc / Drive link", value: doc_id } },
                "local" => rsx! {
                    Field { label: "glob", placeholder: "inbox/*.md", value: glob }
                    PickRow { glob }
                },
                _ => rsx! {
                    Field { label: "Read.ai folder", placeholder: "optional — scope to one folder", value: folder }
                    Field { label: "since", placeholder: "optional — YYYY-MM-DD", value: since }
                },
            }
            if !error().is_empty() {
                div { class: "form-error", "{error}" }
            }
            div { class: "form-actions",
                button { class: "btn-ghost", onclick: move |_| on_cancel.call(()), "Cancel" }
                button { class: "btn-update", onclick: create, "Create" }
            }
        }
    }
}

#[component]
fn Field(label: String, placeholder: String, value: Signal<String>) -> Element {
    let mut value = value;
    rsx! {
        div { class: "form-row",
            label { class: "form-label", "{label}" }
            input {
                class: "input",
                placeholder,
                value: "{value}",
                oninput: move |e| value.set(e.value()),
            }
        }
    }
}

// PickRow offers native OS pickers for a local source, filling the glob field: a chosen
// file becomes an exact-match glob (its path); a chosen folder becomes "<folder>/*" (its
// direct files — Go's globber is non-recursive, and the connector skips subdirectories).
// The dialogs are async so they never block the UI event loop.
#[component]
fn PickRow(glob: Signal<String>) -> Element {
    let mut glob = glob;
    rsx! {
        div { class: "form-row",
            label { class: "form-label", "" }
            div { class: "pick-actions",
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_file().await {
                                glob.set(h.path().display().to_string());
                            }
                        });
                    },
                    "Choose file…"
                }
                button {
                    class: "btn-ghost",
                    onclick: move |_| {
                        spawn(async move {
                            if let Some(h) = rfd::AsyncFileDialog::new().pick_folder().await {
                                glob.set(format!("{}/*", h.path().display()));
                            }
                        });
                    },
                    "Choose folder…"
                }
            }
        }
    }
}

#[component]
fn StatusMsg(kind: String, text: String) -> Element {
    rsx! {
        div { class: "status status-{kind}", "{text}" }
    }
}
