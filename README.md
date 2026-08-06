<div align="center">
  <img src="docs/icon.png" width="84" alt="" />
  <h1>silt</h1>
  <p>Keep an LLM's knowledge base current as its sources keep changing.</p>
</div>

## Why

A pattern Andrej Karpathy has talked about: instead of trusting a model's memory, keep a
hand-curated **wiki** that the LLM reads as its source of truth. It works well — until
the underlying material keeps moving. New call transcripts land every week, shared docs
get edited, notes pile up. Refreshing the wiki's inputs by hand is the tedious part that
makes people give up on it.

silt handles that part. Point it at your sources; it pulls what's new or changed into one
folder and hands your assistant a short list of exactly what changed — so it knows what to
fold into the wiki. It earns its keep when sources change or grow often (meeting
transcripts are the motivating case).

## How it fits

A **vault** is a plain folder with three things: `raw/` (source material, which silt
maintains), `wiki/` (the curated notes your assistant writes), and a `CLAUDE.md` of
instructions. silt only touches `raw/` and reports what changed — it never writes the
wiki. That change list carries its own read instructions, so there's nothing to paste
into the assistant.

## Today

silt is a small desktop app — a Go engine behind a native UI:

- **Sources**: local files, Google Docs / Drive files, Read.ai meeting transcripts.
- **Connect once**: authorize Google or Read.ai from the app itself — no config files or keys to manage.
- **Update**: pull new and changed items; see per-source results and any errors inline.
- **Payload**: preview exactly what your assistant would sync.

## Docs

- Architecture → [`docs/architecture.md`](docs/architecture.md)
- Design decisions → [`docs/decisions/`](docs/decisions/)
- Agent-facing invariants → [`docs/CLAUDE.md`](docs/CLAUDE.md)
