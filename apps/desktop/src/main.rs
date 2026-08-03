// silt-desktop — the Dioxus desktop shell (native Rust UI in a wry webview) talking
// to `silt serve`'s HTTP API. The engine is Go; this is a pure client.
//
//   api    — typed HTTP client (fetch/POST)
//   state  — shared run state (updating set + refresh tick) + the SSE consumer
//   tree   — the raw/ folder-tree model + components
//   ui     — the view components
//   styles — the stylesheet
use dioxus::prelude::*;
use std::collections::HashSet;

mod api;
mod state;
mod styles;
mod tree;
mod ui;

fn main() {
    dioxus::launch(App);
}

#[component]
fn App() -> Element {
    // Run state, shared via context and driven by the SSE consumer.
    let updating = use_context_provider(|| Signal::new(HashSet::<String>::new()));
    let refresh = use_context_provider(|| Signal::new(0u32));
    state::use_events(updating, refresh);

    // Which project is open (None = the list). State-based nav; a router can come later.
    let mut selected = use_signal(|| Option::<String>::None);

    rsx! {
        style { dangerous_inner_html: styles::CSS }
        div { class: "app",
            header { class: "brand",
                div { class: "wordmark", "silt" }
                div { class: "tagline", "knowledge engine" }
            }
            match selected() {
                Some(id) => rsx! {
                    ui::ProjectView { id, on_back: move |_| selected.set(None) }
                },
                None => rsx! {
                    ui::ProjectsList { on_select: move |id| selected.set(Some(id)) }
                },
            }
        }
    }
}
