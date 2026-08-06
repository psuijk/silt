//! Shared run state + the SSE consumer. `Updating` is the set of projects with a run
//! in flight; `Refresh` is a tick bumped when a run finishes so data resources re-fetch
//! (including the last-run outcomes, which are read back from run history via the API).
//! Both are provided by `App` via context and driven here off `GET /events`.
use crate::api::SILT_API;
use dioxus::prelude::*;
use serde::Deserialize;
use std::collections::HashSet;

pub type Updating = Signal<HashSet<String>>;
pub type Refresh = Signal<u32>;

// use_events runs one long-lived task (per App) that reads the SSE stream and keeps
// `updating` + `refresh` in sync with runs anywhere in the app.
pub fn use_events(updating: Updating, refresh: Refresh) {
    use_future(move || async move {
        let client = reqwest::Client::new();
        loop {
            if let Ok(mut resp) = client.get(format!("{SILT_API}/events")).send().await {
                let mut buf = String::new();
                while let Ok(Some(chunk)) = resp.chunk().await {
                    buf.push_str(&String::from_utf8_lossy(&chunk));
                    while let Some(i) = buf.find("\n\n") {
                        let frame: String = buf.drain(..i).collect();
                        buf.drain(..2); // the "\n\n" frame separator
                        apply_frame(&frame, updating, refresh);
                    }
                }
            }
            tokio::time::sleep(std::time::Duration::from_secs(2)).await; // reconnect
        }
    });
}

// apply_frame parses one SSE frame ("event: …\ndata: {…}") and updates run state. It
// tracks run lifecycle (a project is "updating" from any source's start until the run
// finishes); the per-source outcomes themselves are read from history on the refresh
// tick, so this only needs the project id.
fn apply_frame(frame: &str, mut updating: Updating, mut refresh: Refresh) {
    let (mut event, mut data) = ("", "");
    for line in frame.lines() {
        if let Some(v) = line.strip_prefix("event:") {
            event = v.trim();
        } else if let Some(v) = line.strip_prefix("data:") {
            data = v.trim();
        }
    }
    #[derive(Deserialize)]
    struct P {
        project: String,
    }
    let project = serde_json::from_str::<P>(data)
        .map(|p| p.project)
        .unwrap_or_default();
    if project.is_empty() {
        return;
    }
    match event {
        "started" => {
            updating.write().insert(project);
        }
        "run-finished" => {
            updating.write().remove(&project);
            *refresh.write() += 1;
        }
        _ => {}
    }
}
