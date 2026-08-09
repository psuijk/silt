<div align="center">
  <img src="assets/icon.png" width="84" alt="" />
  <h1>silt</h1>
  <p>Keep an LLM-powered wiki current as its source material keeps changing.</p>
</div>

## Why

Andrej Karpathy described building a **wiki you maintain with an LLM**: the model reads
your raw material, writes it up into clean, linked pages, and those pages become the
durable knowledge you and the model work from. It's a great way to accumulate what you
know about a project.

The catch is upkeep. The raw material keeps moving — new call transcripts land every
week, shared docs get edited, notes accumulate — and the wiki quietly goes stale.
Re-feeding the model everything that changed, by hand, is the chore that kills the habit.

silt does that chore. Point it at your sources; it keeps the raw material in one place,
pulls in what's new or changed, and hands the model a short list of exactly what moved —
so it knows what to re-write into the wiki. It pays off most when sources change or grow
often; a steady stream of meeting transcripts is the motivating case.

## How it fits

A **vault** is a plain folder with three parts:

- `raw/` — the source material, which silt keeps current.
- `wiki/` — the pages the model writes and you read.
- `CLAUDE.md` — instructions for the model.

silt only ever touches `raw/` and reports what changed — it never writes the wiki itself.
That change report carries its own read instructions, so there's nothing to paste into
the model.

## Wiring your wiki agent

The wiki is written by a *separate* agent (e.g. Claude Code). It talks to silt over MCP,
so it can check what changed, pull the delta, and mark it ingested itself — no manual
copy-paste. Two one-time steps (the app's home screen has a **Copy** button for each):

**1. Connect the agent to silt's MCP server** — add this to the vault's `.mcp.json`:

```json
{
  "mcpServers": {
    "silt": { "type": "http", "url": "http://localhost:8080/mcp" }
  }
}
```

Or click **Wire MCP** on the project in the app and silt merges that entry into the
vault's `.mcp.json` for you (leaving any other servers intact).

**2. Teach it the workflow** — paste this into the agent's prompt:

```text
You maintain a wiki with the help of "silt", which keeps a project's raw source material
current and tracks what has changed since you last ingested it.

silt exposes these MCP tools — call them with the project id from the vault's silt.md:
- silt_status(project): cheap check — how many `raw/` files are pending (new/changed since
  your last ingestion) and the latest source date. Call it when you start working here.
- silt_get_payload(project): the list of those pending files plus an ingestion "mark". The
  list is POINTERS, not content — open each path and read the file yourself.
- silt_ack_ingested(project, mark): call AFTER merging, passing the mark from the payload.
  This is what stops those items from reappearing next time.
- silt_update(project): pull fresh source material into `raw/` now (does not ingest).

Workflow: when you start, call silt_status. If the sources look stale you may silt_update
first. To ingest: silt_get_payload → open each listed file → merge what's new into `wiki/`
→ silt_ack_ingested with the mark. A file's ABSENCE from a payload means "already
integrated", never "deleted".

Boundaries: silt owns `raw/` — never edit it. You write `wiki/`.
```

silt writes each vault's project id into its `silt.md`, so the agent knows which `project`
to name in those calls.

## Setup

Needs Go 1.26+ and Rust, on macOS.

```bash
git clone https://github.com/psuijk/silt && cd silt
make app                        # builds the engine + the desktop app
open apps/desktop/silt.app
```

Then, in the app:

1. **New project** — pick the folder your vault lives in.
2. **Integrations → Connect** — authorize the sources you use. Read.ai needs nothing; Google Docs needs a one-time client (below).
3. **Add a source**, then hit **Update**.

**Google Docs** needs a one-time OAuth client: in Google Cloud, enable the Drive API and
create a *Desktop* OAuth client, then drop it in a `.env` at the repo root —

```
GOOGLE_CLIENT_ID=…apps.googleusercontent.com
GOOGLE_CLIENT_SECRET=…
```

(For development, `cd apps/desktop && cargo run` runs it without building the bundle.)
