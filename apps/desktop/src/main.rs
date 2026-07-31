// silt-desktop — the Dioxus desktop shell (native Rust UI in a wry webview) that
// talks to `silt serve`'s HTTP API. F1: fetch GET /projects and list them.
use dioxus::prelude::*;
use serde::Deserialize;

const SILT_API: &str = "http://localhost:8080";

fn main() {
    dioxus::launch(App);
}

#[derive(Deserialize, Clone, PartialEq)]
struct Project {
    id: String,
    #[serde(rename = "vaultPath")]
    vault_path: String,
}

async fn fetch_projects() -> Result<Vec<Project>, String> {
    reqwest::get(format!("{SILT_API}/projects"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Project>>()
        .await
        .map_err(|e| e.to_string())
}

#[component]
fn App() -> Element {
    let projects = use_resource(fetch_projects);

    rsx! {
        h1 { "silt" }
        match &*projects.read_unchecked() {
            None => rsx! { p { "Loading…" } },
            Some(Err(e)) => rsx! { p { "Error: {e}" } },
            Some(Ok(list)) if list.is_empty() => rsx! { p { "No projects registered." } },
            Some(Ok(list)) => rsx! {
                ul {
                    for p in list.iter() {
                        li { key: "{p.id}", "{p.id} — {p.vault_path}" }
                    }
                }
            },
        }
    }
}
