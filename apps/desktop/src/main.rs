// silt-desktop — the Dioxus desktop shell (native Rust UI in a wry webview) talking
// to `silt serve`'s HTTP API.
//   F1: list projects (GET /projects).
//   F2a: click a project → show its sources (GET /projects/{id}).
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

#[derive(Deserialize, Clone, PartialEq)]
struct Source {
    key: String,
    #[serde(rename = "type")]
    typ: String,
    dest: String,
}

#[derive(Deserialize, Clone, PartialEq)]
struct ProjectDetail {
    id: String,
    sources: Vec<Source>,
}

async fn fetch_projects() -> Result<Vec<Project>, String> {
    reqwest::get(format!("{SILT_API}/projects"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Project>>()
        .await
        .map_err(|e| e.to_string())
}

async fn fetch_project(id: String) -> Result<ProjectDetail, String> {
    reqwest::get(format!("{SILT_API}/projects/{id}"))
        .await
        .map_err(|e| e.to_string())?
        .json::<ProjectDetail>()
        .await
        .map_err(|e| e.to_string())
}

#[component]
fn App() -> Element {
    // Which project is open (None = the list). State-based nav; a router can come later.
    let mut selected = use_signal(|| Option::<String>::None);

    rsx! {
        style { dangerous_inner_html: CSS }
        div { class: "app",
            header { class: "brand",
                div { class: "wordmark", "silt" }
                div { class: "tagline", "knowledge engine" }
            }
            match selected() {
                Some(id) => rsx! {
                    ProjectView { id, on_back: move |_| selected.set(None) }
                },
                None => rsx! {
                    ProjectsList { on_select: move |id| selected.set(Some(id)) }
                },
            }
        }
    }
}

#[component]
fn ProjectsList(on_select: EventHandler<String>) -> Element {
    let projects = use_resource(fetch_projects);

    rsx! {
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

#[component]
fn ProjectCard(project: Project, on_select: EventHandler<String>) -> Element {
    let id = project.id.clone();
    rsx! {
        div { class: "card", onclick: move |_| on_select.call(id.clone()),
            div { class: "card-main",
                div { class: "card-title", "{project.id}" }
                div { class: "card-sub mono", "{project.vault_path}" }
            }
            div { class: "chevron", "›" }
        }
    }
}

#[component]
fn ProjectView(id: String, on_back: EventHandler<()>) -> Element {
    let fetch_id = id.clone();
    let detail = use_resource(move || fetch_project(fetch_id.clone()));

    rsx! {
        button { class: "back", onclick: move |_| on_back.call(()), "← projects" }
        h2 { class: "view-title", "{id}" }
        div { class: "section-label", "sources" }
        match &*detail.read_unchecked() {
            None => rsx! { p { class: "muted", "Loading…" } },
            Some(Err(e)) => rsx! { StatusMsg { kind: "error", text: "{e}" } },
            Some(Ok(d)) if d.sources.is_empty() => rsx! {
                StatusMsg { kind: "empty", text: "This project has no sources." }
            },
            Some(Ok(d)) => rsx! {
                section { class: "list",
                    for s in d.sources.iter() {
                        div { class: "source-row", key: "{s.key}",
                            div { class: "source-main",
                                div { class: "source-key mono", "{s.key}" }
                                div { class: "source-dest mono", "raw/{s.dest}/" }
                            }
                            span { class: "badge", "{s.typ}" }
                        }
                    }
                }
            },
        }
    }
}

#[component]
fn StatusMsg(kind: String, text: String) -> Element {
    rsx! {
        div { class: "status status-{kind}", "{text}" }
    }
}

const CSS: &str = r#"
:root {
  --bg: #0d0f13;
  --surface: #16191f;
  --surface-hover: #1b1f27;
  --border: #262b34;
  --border-hover: #3a4152;
  --text: #e8eaed;
  --muted: #9aa0aa;
  --faint: #6b7280;
  --accent: #8b7cf6;
  --accent-soft: rgba(139, 124, 246, 0.14);
  --danger: #f47174;
  --mono: ui-monospace, "SF Mono", Menlo, monospace;
}
* { box-sizing: border-box; }
html, body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font-family: -apple-system, system-ui, "Segoe UI", sans-serif;
  font-size: 14px;
  -webkit-font-smoothing: antialiased;
}
.mono { font-family: var(--mono); }
.muted { color: var(--muted); }

.app { max-width: 680px; margin: 0 auto; padding: 40px 24px 64px; }

.brand { display: flex; align-items: baseline; gap: 10px; margin-bottom: 28px; }
.wordmark {
  font-size: 24px; font-weight: 700; letter-spacing: -0.02em;
  background: linear-gradient(120deg, #b6a9ff, #8b7cf6);
  -webkit-background-clip: text; background-clip: text; color: transparent;
}
.tagline { color: var(--faint); font-size: 12.5px; letter-spacing: 0.02em; }

.list { display: flex; flex-direction: column; gap: 8px; }

.card {
  display: flex; align-items: center; justify-content: space-between;
  padding: 15px 16px; background: var(--surface);
  border: 1px solid var(--border); border-radius: 11px;
  cursor: pointer; transition: all 0.14s ease;
}
.card:hover {
  background: var(--surface-hover); border-color: var(--border-hover);
  transform: translateY(-1px);
}
.card-title { font-weight: 600; font-size: 15px; }
.card-sub { color: var(--muted); font-size: 12px; margin-top: 3px; }
.chevron { color: var(--faint); font-size: 20px; line-height: 1; }

.back {
  background: none; border: none; color: var(--muted); cursor: pointer;
  font-size: 13px; padding: 4px 0; margin-bottom: 4px; transition: color 0.14s;
}
.back:hover { color: var(--accent); }
.view-title { font-size: 21px; font-weight: 650; margin: 6px 0 22px; letter-spacing: -0.01em; }

.section-label {
  text-transform: uppercase; letter-spacing: 0.08em; font-size: 11px;
  font-weight: 600; color: var(--faint); margin-bottom: 10px;
}

.source-row {
  display: flex; align-items: center; justify-content: space-between;
  padding: 13px 16px; background: var(--surface);
  border: 1px solid var(--border); border-radius: 10px;
}
.source-key { font-size: 13.5px; font-weight: 500; }
.source-dest { color: var(--muted); font-size: 12px; margin-top: 3px; }
.badge {
  background: var(--accent-soft); color: var(--accent);
  font-size: 11px; font-weight: 600; letter-spacing: 0.03em;
  padding: 3px 9px; border-radius: 6px; text-transform: lowercase;
}

.status { padding: 18px; border-radius: 10px; font-size: 13px; text-align: center; }
.status-empty { color: var(--muted); border: 1px dashed var(--border); }
.status-error { color: var(--danger); background: rgba(244, 113, 116, 0.08); }
"#;
