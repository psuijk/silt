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
    pub key: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub dest: String,
    #[serde(default)]
    pub synced: bool, // false = never been through a run (uninitialized)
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
    #[serde(rename = "type")]
    pub kind: String, // source connector type (gdoc, readai, …)
    #[serde(rename = "sourceKey", default)]
    pub source_key: String,
    pub date: String,
}

#[derive(Deserialize, Clone, PartialEq)]
pub struct Connection {
    pub provider: String,
    pub connected: bool,
    #[serde(default)]
    pub connecting: bool,
    #[serde(default)]
    pub error: String,
}

// SourceOutcome is one source's result in a project's most recent run.
#[derive(Deserialize, Clone, PartialEq)]
pub struct SourceOutcome {
    pub source: String,
    pub written: i64,
    pub pulled: i64,
    pub failed: i64,
    #[serde(default)]
    pub errors: Vec<String>,
}

pub async fn last_run(project: String) -> Result<Vec<SourceOutcome>, String> {
    reqwest::get(format!("{SILT_API}/projects/{project}/lastrun"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<SourceOutcome>>()
        .await
        .map_err(|e| e.to_string())
}

pub async fn connections() -> Result<Vec<Connection>, String> {
    reqwest::get(format!("{SILT_API}/connections"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Connection>>()
        .await
        .map_err(|e| e.to_string())
}

#[derive(Deserialize)]
struct ConnectStarted {
    #[serde(rename = "authorizeUrl")]
    authorize_url: String,
}

// connect begins a provider's OAuth flow and returns the consent URL the caller should
// open in the user's browser. The backend awaits the redirect in the background; the
// caller then polls `connections()` until the provider reports connected.
pub async fn connect(provider: String) -> Result<String, String> {
    let resp = reqwest::Client::new()
        .post(format!("{SILT_API}/connect/{provider}"))
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        let started = resp
            .json::<ConnectStarted>()
            .await
            .map_err(|e| e.to_string())?;
        Ok(started.authorize_url)
    } else {
        let code = resp.status();
        let body = resp.text().await.unwrap_or_default();
        Err(format!("{code}: {}", body.trim()))
    }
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

// payload fetches the composed manifest (markdown) — the pointer list the LLM would
// sync. Read-only; does not advance the ingestion watermark.
pub async fn payload(project: String) -> Result<String, String> {
    let resp = reqwest::get(format!("{SILT_API}/payload/{project}"))
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        resp.text().await.map_err(|e| e.to_string())
    } else {
        Err(format!("server returned {}", resp.status()))
    }
}

pub async fn artifacts(id: String) -> Result<Vec<Artifact>, String> {
    reqwest::get(format!("{SILT_API}/projects/{id}/artifacts"))
        .await
        .map_err(|e| e.to_string())?
        .json::<Vec<Artifact>>()
        .await
        .map_err(|e| e.to_string())
}

async fn delete(url: String) -> Result<(), String> {
    let resp = reqwest::Client::new()
        .delete(url)
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        Ok(())
    } else {
        Err(format!("server returned {}", resp.status()))
    }
}

pub async fn disconnect(provider: String) -> Result<(), String> {
    delete(format!("{SILT_API}/connect/{provider}")).await
}

pub async fn delete_project(id: String) -> Result<(), String> {
    delete(format!("{SILT_API}/projects/{id}")).await
}

pub async fn delete_source(project: String, key: String) -> Result<(), String> {
    delete(format!("{SILT_API}/projects/{project}/sources/{key}")).await
}

#[derive(serde::Deserialize)]
struct WireResult {
    outcome: String,
}

// wire_mcp asks silt to add its server to the vault's .mcp.json (the explicit "Wire MCP"
// action). Ok(outcome) is "created" or "merged"; Err carries the server's message — most
// notably when an existing .mcp.json can't be parsed and silt refuses to touch it, so the
// UI can point the user at Copy MCP config instead.
pub async fn wire_mcp(project: String) -> Result<String, String> {
    let resp = reqwest::Client::new()
        .post(format!("{SILT_API}/projects/{project}/mcp-config"))
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if resp.status().is_success() {
        let r = resp.json::<WireResult>().await.map_err(|e| e.to_string())?;
        Ok(r.outcome)
    } else {
        let code = resp.status();
        let body = resp.text().await.unwrap_or_default();
        Err(format!("{code}: {}", body.trim()))
    }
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

// add_source adds a source; the server derives a unique key (the UI doesn't ask for one).
pub async fn add_source(
    id: String,
    dest: String,
    typ: String,
    config: std::collections::HashMap<String, String>,
) -> Result<(), String> {
    let body = serde_json::json!({ "dest": dest, "type": typ, "config": config });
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
