# CLAUDE.md — silt engine

Silt is an optional automation layer that pulls source material (transcripts,
tickets, docs) into a **vault's** `raw/` tree, tracks what changed, and hands a
downstream agent a **self-describing manifest** pointing at the new/changed files.
The app (CLI + UI) is _pointed at_ vaults; the engine owns its own DB. Silt
organizes and tracks source documents — it is **not** a context/memory/session
store.

## Invariants (do not violate — these are non-local and easy to break)

- **Engine never writes `wiki/`.** Silt organizes `raw/`, indexes it, and emits a
  pointer manifest. Merging into the wiki is the downstream agent's job.
- **The payload is a self-describing manifest of pointers, never inlined content.**
  It lists files (paths + light provenance) and carries its own "how to read me"
  preamble (0008). The consumer opens the files itself; never concatenate file
  bodies. It is composed **on demand**, not written per run (0011).
- **`raw/` is the ingestion input; transform is deterministic ETL into it.** When a
  source declares a transform it runs **before** the `raw/` write and its output
  _is_ the `raw/` file — there is no `derived/` layer. **Transform is deterministic
  and non-interpretive: it never summarizes or interprets.** Interpretation happens
  once, at ingestion (`raw/` → `wiki/`), never in silt (0007).
- **`raw/` is latest-only (0015).** One file + one index row per (project,
  source_key, source_id) — `source_id` is the source's native id, unique only within
  its source; a changed item **overwrites** its file (atomic) and updates its row —
  no revisions or history. Cross-source path collisions are still an error.
  Pre-transform bytes may be kept as an optional engine-side **source cache**
  (re-transform/audit only, never detection).
- **`Store` and `blobs` are constructor-injected providers; config lives in `Store`.**
  Never call `os.ReadFile`/`os.WriteFile` for blob content directly — it goes through
  `blobs`. The engine owns one central DB behind `Store` (registry + source config +
  index + cursors + ingestion watermark + history); `project.yml` is import/export
  helpers over it (0006/0013). There is **no** separate `config` provider.
- **Change-detection lives inside each connector's `Pull`.** No `StateStrategy`.
  Change-token connectors persist an opaque cursor; date/hash **steady-state**
  detection is derived from the index, where `content_hash` holds the **source
  (pre-transform) hash**. **Exception (0019):** a date-based connector doing deep
  historical **backfill** may use the cursor to hold its ascending-window *frontier*
  (which the index can't express); steady-state detection stays index-derived. Deep
  backfill also makes the engine **loop `Pull`** per source until the cursor stops
  advancing (0019) — steady-state is still a single iteration.
- **A source's destination is the config block it's under.** No per-source `dest`
  field. Many sources may share a folder; each artifact is owned by one source
  (`source_key`). No two sources in a folder claim the same path.
- **The ingestion watermark advances on ack, not on run.** A run never advances it;
  only a downstream `ack_ingested` does (0011) — this is what makes deltas survive
  multiple runs between ingestions.
- **Failure isolation is per-source and per-item, never per-project.** A `Pull`
  error fails that source; a transform error fails that item (no `raw/` artifact is
  written for it); the run continues and the on-demand payload still lists
  everything that succeeded. Folder batching groups order/reporting/policy — never
  fate. **Do not add a per-source lifecycle hook** (it erodes isolation).
- **Vaults are silt-agnostic; the app is pointed at them.** A vault is `CLAUDE.md` +
  `raw/` + `wiki/` (+ a `silt.md` pointer on init) and holds no engine state. No
  `workspace.yml`, no submodule. The binary and its commands are **`silt`** (not
  `wiki` — `wiki/` is the output).

## Working agreement (how to build with me)

I want granular oversight and to understand every line. Follow this on every
build task:

- **Plan before code.** State what you're about to do and why; wait for my go
  before writing.
- **Small, reviewable increments.** One logical piece at a time — never a whole
  feature in one shot. If an increment would exceed ~a screen of code or touch
  more than one concern, split it further and check in.
- **Stop and wait after each increment** for my review before continuing.
- **Explain as you go.** For each new piece, tell me in plain terms what it does
  and why, so I can follow every line.
- **If a step turns out bigger than expected, stop and check in** rather than
  pressing on.
- **No unrequested scope, no speculative abstractions.** The architecture states
  what is deliberately _not_ built (the "recognized, not built" seams, the
  fixed item pipeline, etc.). Mentions of future seams in the docs are **not**
  build instructions — do not scaffold them unless I ask.
- **Build milestone by milestone** (see `docs/architecture.md` milestones), and
  within a milestone go interface → implementation → test. The milestones are
  vertical slices sized for exactly this kind of incremental review.

## Where to read

- Full architecture, interfaces, config, pipeline, milestones →
  `docs/architecture.md`
- Why a given decision was made (and why some things were deliberately _not_
  built) → `docs/decisions/` (the topology, raw/transform model, UI/API, and
  consumption protocol are ADRs 0006–0015)

## Conventions

- Reference docs by filename + heading, not by section number (numbers move).
- When architecture behavior changes, update `docs/architecture.md` and add a new
  ADR in `docs/decisions/` — do not edit an existing ADR (see 0001's format).
