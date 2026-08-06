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
