# CLAUDE.md — silt engine

Silt pulls source material (transcripts, tickets, docs) into an organized `raw/`
tree, tracks what changed, and emits a manifest `payload.md` that points a
downstream agent at the new/changed files. Silt organizes and tracks source
documents — it is **not** a context/memory/session store.

## Invariants (do not violate — these are non-local and easy to break)

- **Engine never writes `wiki/`.** Silt organizes `raw/`, indexes it, and emits a
  pointer manifest. Merging into the wiki is the downstream agent's job.
- **The payload is a manifest of pointers, never inlined content.** It lists
  files (paths + light provenance). The consumer opens the files itself. Never
  concatenate file bodies into the payload.
- **`Store`, `blobs`, and `config` are constructor-injected providers.** Never
  call `os.ReadFile`/`os.WriteFile` for blobs or config directly, anywhere. All
  blob writes/reads and config reads go through the injected providers. v1 ships
  local-disk implementations.
- **Change-detection lives inside each connector's `Pull`.** There is no
  `StateStrategy` abstraction. Only change-token connectors persist state (an
  opaque cursor); date/hash detection is derived from what's already indexed.
- **A source's destination is the config block it's under.** No per-source
  `dest` field. Many sources may share a folder; each artifact is owned by one
  source (`source_key`). No two sources in a folder claim the same path.
- **Raw is immutable and append-only.** An edited doc writes a new revision;
  never mutate an existing one.
- **Failure isolation is per-source and per-item, never per-project.** A `Pull`
  error fails that source; a transform error fails that item; the run continues
  and still emits a payload. Folder batching groups order/reporting/policy —
  never fate. **Do not add a per-source lifecycle hook** (it erodes isolation).

## Where to read

- Full architecture, interfaces, config, pipeline, milestones →
  `docs/architecture.md`
- Why a given decision was made (and why some things were deliberately _not_
  built) → `docs/decisions/`

## Conventions

- Reference docs by filename + heading, not by section number (numbers move).
- When architecture behavior changes, update `docs/architecture.md` and add a new
  ADR in `docs/decisions/` — do not edit an existing ADR (see 0001's format).
