//! Typed HTTP client for `silt serve` — the API structs the UI consumes plus the
//! fetch/POST calls. The desktop app is a pure client (the engine is Go).
use serde::Deserialize;

pub const SILT_API: &str = "http://localhost:8080";

#[derive(Deserialize, Clone, PartialEq)]
pub struct Project {
    pub id: String,
    #[serde(rename = "vaultPath")]
    pub vault_path: String,
    #[serde(rename = "updatedAt")]
    pub updated_at: String,
}

#[derive(Deserialize, Clone, PartialEq)]
pub struct Source {
    pub dest: String,
}

#[derive(Deserialize, Clone, PartialEq)]
pub struct ProjectDetail {
    #[serde(rename = "updatedAt")]
    pub updated_at: String,
    #[serde(default)]
    pub sources: Vec<Source>,
}

#[derive(Deserialize, Clone, PartialEq)]
pub struct Artifact {
    pub path: String, // vault-relative, e.g. "raw/transcripts/2026-07/x.txt"
    pub title: String,
    pub date: String,
}

pub async fn projects() -> Result<Vec<Project>, String> {
    reqwest::get(format!("{SILT_API}/projects"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Project>>()
        .await
        .map_err(|e| e.to_string())
}

pub async fn project(id: String) -> Result<ProjectDetail, String> {
    reqwest::get(format!("{SILT_API}/projects/{id}"))
        .await
        .map_err(|e| e.to_string())?
        .json::<ProjectDetail>()
        .await
        .map_err(|e| e.to_string())
}

pub async fn artifacts(id: String) -> Result<Vec<Artifact>, String> {
    reqwest::get(format!("{SILT_API}/projects/{id}/artifacts"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Artifact>>()
        .await
        .map_err(|e| e.to_string())
}

// trigger_update kicks off a run (fire-and-forget; the SSE stream reports progress).
pub async fn trigger_update(id: String) {
    let _ = reqwest::Client::new()
        .post(format!("{SILT_API}/update/{id}"))
        .send()
        .await;
}

// create_project registers a new project (the "New project" form). vault_path must be
// an existing directory the app resolved via the OS folder picker.
pub async fn create_project(id: String, vault_path: String) -> Result<(), String> {
    let body = serde_json::json!({ "id": id, "vaultPath": vault_path });
    let resp = reqwest::Client::new()
        .post(format!("{SILT_API}/projects"))
        .json(&body)
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(format!("server returned {}", resp.status()))
    }
}

pub async fn add_source(
    id: String,
    key: String,
    dest: String,
    typ: String,
    config: std::collections::HashMap<String, String>,
) -> Result<(), String> {
    let body = serde_json::json!({ "key": key, "dest": dest, "type": typ, "config": config });
    let resp = reqwest::Client::new()
        .post(format!("{SILT_API}/projects/{id}/sources"))
        .json(&body)
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(format!("server returned {}", resp.status()))
    }
}
