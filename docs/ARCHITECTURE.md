# Knowledge Engine — Architecture Specification

> **Purpose:** a build spec for a coding agent. Defines architecture, interfaces,
> directory layout, config schema, persistence, trigger/deployment model, and a
> milestone plan for a per-project knowledge-ingestion engine. It does **not**
> implement anything — it defines the seams so implementation is filling in
> closed abstractions.
>
> **Language:** Go (§17). **DB:** SQLite behind a `Store` interface (§6).
> **Deployment:** CLI now; containerized `serve` later, same binary (§9–§10).
> **Payload:** a _manifest of pointers_, never concatenated content (§4.4).

---

## 1. What we're building

An engine that, per consulting project, pulls raw source material (Read.ai
transcripts, Jira issues, Google Docs, …), stores each item as its own immutable
file in an organized `raw/` tree, optionally transforms items a model can't read
(or that we deliberately reshape), and writes a manifest `payload.md` that
**points the coding agent at what's new/changed**. The agent then opens those
files itself and merges them into an evolving "karpathy-style" wiki.

**The engine never touches the wiki, and never inlines file bodies into the
payload.** It organizes `raw/`, indexes it, and emits a pointer list. Merge is
out of scope by design (§16).

### Governing principle: OCP, applied architecturally

Every axis along which the system grows is a **closed abstraction with an open
registration/adapter point**. Adding capability = adding an implementation, not
editing engine core.

| Axis                                            | Abstraction         | You extend by…                                                       |
| ----------------------------------------------- | ------------------- | -------------------------------------------------------------------- |
| Data sources (incl. their own change-detection) | `Connector`         | writing + registering a connector                                    |
| Format/reshape ops                              | `Transformer`       | registering a built-in **or** naming an external program (§4.2)      |
| Payload format                                  | `ManifestWriter`    | writing + registering a manifest writer                              |
| Persistence                                     | `Store`             | writing a store impl (SQLite now, Postgres later)                    |
| Invocation / triggers                           | `Engine` + adapters | writing a new trigger adapter (CLI, cron, webhook) over `Engine.Run` |

Note there is **no separate change-detection abstraction** — see §4.3 for why it
folded into `Connector`.

A **second class** of extension complements this table: **lifecycle seams** —
batch boundaries in the run loop (project, folder, …) with `begin`/`finalize`
hooks where grouped-level policy attaches. These are registered in §8.2,
_including seams deliberately left absent_, so the growth path stays on record.

---

## 2. Repository topology

The **engine is its own Go module/repo**, consumed as a git **submodule** inside
a private "wiki-collection" repo, so others can reuse the engine without
importing anyone's KB.

```
wiki-collection/                 # PRIVATE parent repo (your KB)
├── engine/                      # git submodule → reusable public engine repo (Go)
├── workspace.yml                # project roots, global defaults, DB path
├── knowledge.db                 # SQLite (workspace-level index/cursors/history)  (git-ignored)
└── projects/
    ├── client-a/
    │   ├── project.yml          # declarative config
    │   ├── transformers/        # OPTIONAL external transformers — ANY language (§4.2, §5)
    │   │   └── redact_client.py
    │   ├── raw/                 # organized tree of individual immutable files  (git-ignored, §14)
    │   │   ├── transcripts/2026-07/mtg-abc.vtt
    │   │   └── references/architecture-guide.md
    │   ├── derived/             # transform outputs (regenerable)               (git-ignored)
    │   ├── wiki/                # karpathy wiki — engine NEVER writes here
    │   └── payload.md           # manifest of pointers; the coding agent's input
    └── client-b/ …
```

The DB is a single **workspace-level** file: one handle, and history/jobs are
cross-project. Content stays on the filesystem as individual files under
`raw/`+`derived/`; the DB stores only the _index_ to them (§6). External
transformer code is parent-side and not Go.

### The submodule contract

The engine's exported Go API is a **versioned contract**. Keep the exported
surface (the §4 interfaces) small and stable; because Go interfaces are
compile-time checked, breaking it is a **build error for consumers**, not a
runtime surprise. Semver + tags; parent pins to a tag/commit.

---

## 3. Domain model

Plain structs; persistence lives behind `Store` (§6), so the model is
storage-agnostic.

- **`RawArtifact`** — one immutable pulled file. `SourceKey` (which source owns
  it), `SourceType`, `SourceID`, `Revision` (monotonic per `SourceID`),
  `FetchedAt`, `OccurredAt?` (semantic timestamp for date-based sources),
  `NativeMIME`, `ContentHash`, `PayloadPath` (the file on disk), `Metadata`.
  **Immutable & append-only** — an edited doc writes a _new_ revision, never
  mutates one.
- **`DerivedArtifact`** — transformer output over one `RawArtifact`; regenerable.
  Mirrors raw plus `Transformer` and `SourceRevision`.
- **`ArtifactRef`** — what the payload is built from: `SourceKey`, `SourceType`,
  `Path` (and `DerivedPath?`), `Title?`, `OccurredAt?`, `FetchedAt`, `Revision`.
  **Metadata + pointer only — never the file body.** This is the whole reason
  the payload can be a manifest: it's assembled from index rows, not content.
- **`Existing`** (interface, §4.1) — a read-only view the engine hands a
  connector over _its own_ already-indexed artifacts, so the connector can
  decide what's new: `Latest() (time.Time, bool)`, `HasHash(h) bool`,
  `Has(sourceID) bool`. Scoped by `SourceKey`.
- **`Cursor`** (interface, §4.1) — get/set one opaque string, persisted by the
  engine. **Only connectors whose "what's new" can't be derived from `Existing`
  touch it** (see §4.3).
- **`ProjectConfig` / `SourceConfig`** — parsed & validated `project.yml` (§7).
  Authored grouped-by-destination (folders, with sources nested under them); the
  parser flattens it to a flat `[]SourceConfig`, each carrying its resolved
  `(dest, layout)` from its block. Each connector decodes its own `config:` block
  (§4.5).
- **`Job`** — a queued unit for async triggers (§9): `Project`, `SourceKey?`,
  `EventID?` (idempotency), `Status`, timestamps, `Attempts`.
- **`RunReport`** — per-source counts (pulled/written/transformed/**failed**),
  captured errors (incl. transformer stderr), whether payload was rewritten.

---

## 4. Core interfaces (the OCP seams)

Go interfaces on the exported surface; concrete impls register by string key.

### 4.1 Connector — _knows the source AND how to tell what's new_

```go
type Connector interface {
    Type() string
    ParseConfig(raw yaml.Node) (SourceConfig, error)
    // Pull compares the source against what's already indexed for THIS source
    // (via existing) and returns only new/changed content. A date-based source
    // returns many; a single-doc source returns 0 or 1. Token-based sources
    // read/write the opaque cursor; others ignore it.
    Pull(ctx, cfg SourceConfig, existing Existing, cursor Cursor) ([]RawContent, error)
}
```

`RawContent` = native bytes/text + `SourceID` + mime + metadata (incl. semantic
`OccurredAt` where the source has one). The engine writes each into the `raw/`
tree (§6.2) and indexes it.

Connector knows _where data comes from_ and _how it detects change_; it does
**not** know output format (transformer's job) or filesystem layout (resolver's
job, §6.2).

### 4.2 Transformer — _knows the format/reshape_ (conditional, usually skipped, exec-capable)

Default path is `pull → raw → payload pointer` with **no transform**. Fires only
when a source declares one: unreadable format (binary `.docx`, image-only PDF)
or deliberate reshape (redact, pre-summarize). One Go interface:

```go
type Transformer interface {
    Name() string
    Apply(ctx, raw RawArtifact) (DerivedArtifact, error)
}
```

Two implementation kinds:

1. **Built-in** — compiled in (`docx_to_md`, `pdf_ocr_to_md`, `redact`).
2. **External (`ExecTransformer`)** — shells out to an arbitrary program per the
   wire protocol (§5). Any language, so format/OCR/LLM work stays in Python
   while the engine stays a lean Go binary.

Both satisfy `Transformer`; config picks which (§7). **v1 trigger is DECLARED**
(no auto-detect); one decision point leaves room for a future `Detect()`.

**Failure isolation:** a transform failure (non-zero exit, timeout, bad output)
is recorded against **that item**, raw is retained (it's written first), and the
run continues — other items and other sources are unaffected, and it never fails
the project. A re-run after fixing the transformer regenerates derived from raw
with **no re-fetch**.

### 4.3 Why there is no `StateStrategy`

Earlier drafts had a pluggable change-detection object. It's gone: **detection
is intrinsic to each connector**, because "what's new" is almost always
_derivable from what you already hold_, and each connector knows its own answer.

- **Date-based** (Read.ai, Jira): "what's new" = everything after the latest
  item I already have. `existing.Latest()` gives that; the connector queries its
  API for anything newer. **No persisted state** — the folder/index _is_ the
  bookmark.
- **Content-hash** (a hand-dropped `.md`, or any source with no cursor): "did it
  change" = `!existing.HasHash(hashOfFetched)`. Also derivable; **no persisted
  state.**
- **Change-token** (Google Docs via Drive `changes`): the token is opaque and
  has **no representation in the files** — you can't reconstruct it from what
  you hold. This is the _one_ case needing persisted state, so it's the _only_
  thing in the cursor store.

Cardinality is likewise just a property of a connector's `Pull`, not a separate
concept: Read.ai returns many (one-to-many), each Google Doc returns one
(one-to-one). The run loop iterates whatever comes back — identical code.

### 4.4 ManifestWriter — _assembles the payload (pointers, not bodies)_

```go
type ManifestWriter interface {
    Name() string
    Render(refs []ArtifactRef, cfg OutputConfig) (string, error)
}
```

The payload is a **manifest**: a list that points at the individual files in
`raw/` (or their `derived/` version when one exists), with light descriptors
(title, date, provenance) pulled from the index. It **never loads or
concatenates file bodies** — the coding agent opens the files itself at the
listed paths. `refs` comes straight from `Store.ArtifactsForWindow` (index rows),
so the writer never sees content. Example output:

```
# payload — client-a — 2026-07-17
New/changed since last run (3):

## transcripts
- raw/transcripts/2026-07/mtg-abc.vtt   — "ACME weekly sync", 2026-07-14
- raw/transcripts/2026-07/mtg-def.vtt   — "ACME arch review", 2026-07-16

## references
- raw/references/architecture-guide.md  — "Architecture guide", updated 2026-07-15
```

Default window is `since_last_payload` (a delta worklog); `latest`/`all` give a
full index instead (§7). One built-in writer (`markdown_manifest`); registered so
alternate formats (e.g. JSON) are additive.

### 4.5 Store — _knows persistence_

Everything durable is behind one interface so SQLite→Postgres is an adapter swap.
**Content files are NOT here — they stay on disk; the store holds the index,
cursors, history, and the job queue.**

```go
type Store interface {
    // per-source views for detection (§4.1) — scoped by source_key
    ExistingFor(project, sourceKey string) (Existing, error)
    CursorFor(project, sourceKey string) (Cursor, error)   // opaque; only token connectors use it
    SaveCursor(project, sourceKey, token string) error
    // artifact index (files live on disk; rows point to them)
    NextRevision(project, sourceID string) (int, error)
    PutRawArtifact(a RawArtifact) error
    PutDerivedArtifact(d DerivedArtifact) error
    ArtifactsForWindow(project string, w Window) ([]ArtifactRef, error)  // pointers, not bodies
    // run history
    RecordRun(r RunReport) error
    LastPayloadAt(project string) (time.Time, error)   // for window=since_last_payload
    // queue (async triggers, §9)
    Enqueue(j Job) error            // dedupe on EventID
    ClaimJob(ctx) (*Job, error)     // atomic claim for a worker
    CompleteJob(id string, status JobStatus, report *RunReport) error
}
```

### 4.6 Registries & config decoding

Generic `Registry[T]` keyed by string, populated at `init()` — **all Go types
are compiled in** (external behavior enters via the exec transformer, §5).
`Engine` receives registries **and a `Store`** by construction (DI) so tests
inject fakes. Per-source `config:` blocks stay as raw `yaml.Node`, decoded by the
resolved connector's `ParseConfig` — schema knowledge stays in the connector.

---

## 5. Wire protocol for external transformers

A contract in its own right (every external transformer depends on it; harder to
change than in-process code).

- **Content** → child **stdin** (raw file's native bytes/text).
- **Metadata** → **flags/env**: `--source-type --source-id --revision --mime --raw-path`.
- **Result** → **stdout** (markdown).
- **Diagnostics** → **stderr** (captured into `RunReport`).
- **Exit code** → `0` success; non-zero fails **that item only** (§4.2).

Engine-side (the interop reps worth doing right):

- **No pipe deadlock** — drain stdout/stderr concurrently while writing stdin.
- **Timeout + cancellation** — run under `context.Context`; on expiry kill the
  child _process group_, not just the parent.
- **Error surfacing** — attach stderr + exit reason to the item's report entry.

**Trust note:** `exec:` runs whatever the project config names — fine for your
own projects; flag prominently if the engine is ever consumed with
third-party-authored configs (arbitrary code execution by design).

---

## 6. Persistence & storage layout

### 6.1 The database

**Start with SQLite; treat it as replaceable via `Store` (§4.5).** Your scale (a
few projects, occasional updates) doesn't need more; SQLite's zero-ops single
file is ideal locally. The single-writer limit is a non-issue for the CLI and
manageable for a low-volume `serve` box with WAL; swap Postgres/Azure SQL behind
`Store` if concurrency ever grows.

**DB stores the _index_, not content.** Individual files live on disk under
`projects/*/raw|derived/`; DB rows carry `PayloadPath` + hashes. This keeps the
DB small, keeps `raw/` independently git-ignorable, and makes the queryable
things (latest-per-source, window selection, dedupe) actual queries.

Note what's **absent**: no `watermark` or `hashes` columns. Both are derivable
from `raw_artifact` rows filtered by `source_key` (§4.3), so they aren't stored.
The only persisted per-source state is the opaque `cursor` for token connectors.

Rough schema (SQLite):

```
cursor(project, source_key, token, updated_at,
       PRIMARY KEY(project, source_key))          -- ONLY token connectors write here
raw_artifact(id, project, source_key, source_type, source_id, revision,
             fetched_at, occurred_at, mime, content_hash, payload_path, metadata_json,
             UNIQUE(project, source_id, revision))
derived_artifact(id, raw_artifact_id, transformer, path, created_at)
run(id, project, trigger, started_at, finished_at, status, report_json)
job(id, project, source_key NULL, event_id NULL UNIQUE, status, enqueued_at,
    claimed_at NULL, attempts)        -- UNIQUE(event_id) gives webhook idempotency
```

`source_key` on `raw_artifact` is what lets several sources share one folder and
stay disentangled (§6.2). Go specifics: `database/sql` +
**`modernc.org/sqlite`** (pure-Go, **no cgo** — preserves the static binary),
**`sqlc`** for type-safe queries, **`goose`** (or embedded SQL) for migrations.
The `.db` is **git-ignored** (§14); migrations run on startup.

### 6.2 Filesystem layout & path resolution

Where a file lands under `raw/` is **config-driven, resolved by the storage
layer** — not the connector, not the transformer. (Layout can't live in a
transformer: transform is rare/optional, and raw is written _before_ transform,
so a transformer can't influence the raw path anyway.)

**Destination is a config block, not a per-source field.** Config is grouped by
destination folder (§7): several sources are listed _under_ a folder, and that
nesting — not a `dest:` field on each source — is what says where their files
land. Many sources may share one folder; each artifact is owned by exactly one
source (`source_key`). This is what makes a mixed folder work — e.g.
`raw/references/` holding two change-token Google Docs _and_ a hand-dropped
`.md`, each from its own source, each detected its own way, disentangled in the
index by `source_key`. Two rules: within a folder, no two sources claim the same
file path; and there is **no per-source destination override** — a source's
files always land in the block it's written under, so a source can never
secretly redirect elsewhere.

Folder-level settings (`layout` today; transform defaults or retention later)
are stated **once** on the block and apply to every source in it, overridable
per source where it makes sense. `layout`:

```yaml
references: # the folder IS the block heading
  layout: "{title}.md" # stated once for the whole folder
  sources: […]
```

Omitting `layout` defaults to `{source_id}/{revision}.{ext}` (immutability-safe).
The parser folds this grouped form into a flat list of resolved sources — each
carrying its resolved `(dest, layout)` — so everything downstream (`SourceConfig`,
the pipeline, the resolver) is unchanged; grouping is purely an authoring/parse
concern.

The **`PathResolver`** expands the template per artifact, governed by:

- **Explicit vocabulary** (not arbitrary): `{source_id}`, `{revision}`, `{ext}`,
  `{date:<go-layout>}`, `{title}` (slugified), `{meta.<key>}`.
- **Dates are semantic, not fetch-time.** `{date}` uses the artifact's
  `OccurredAt` (meeting date) where present, else `FetchedAt`.
- **Dynamic folder creation is free** — `os.MkdirAll` on the resolved parent.
- **Immutability preserved under any template.** Revision 1 uses the clean path;
  revision >1 auto-inserts `.r{n}` before the extension if the template doesn't
  encode `{revision}`. Never silently overwrites a file whose hash differs —
  differing-content collision is an error. (Single-fetch meetings stay clean;
  the ongoing-edited doc under change-token stays safe.)
- **Path-traversal confined.** `dest` and every expanded segment are sanitized:
  reject `..`/absolute paths, slugify metadata, assert every path stays under
  `projects/<name>/raw/`.

`derived/` mirrors the same resolver with a `derived/` base.

### 6.3 Storage & config chokepoints (v1 discipline)

**Every blob write goes through one internal function; every config read goes
through one internal function.** Not interfaces, not registries — just a single
door each. In v1 `blobs.Write(path, data)` wraps `os.WriteFile` and
`config.Load(project)` wraps `os.ReadFile` + parse. Nothing else in the codebase
calls `os.WriteFile`/`os.ReadFile` for blobs or config directly.

This costs almost nothing now and is the difference between extension and rewrite
later (§20). The assumption "blobs live on local disk / config is a file at a
path" then exists in exactly _one_ place, so swapping in object storage or a
config provider is changing one function body, not hunting fifty call sites. The
failure mode this prevents is not a wrong abstraction — it's the same syscall
memorized across the code, which is what turns a provider swap into a refactor.
Applies equally to blob _reads_ (transform inputs, re-derivation) and to the
`.state`/cursor path if any file access remains outside `Store`.

**Inject these the same way as `Store`.** `Engine` already receives `Store` and
the registries by construction (§4.6); the `blobs` and `config` providers go in
that same constructor. Their v1 implementations are the local-disk defaults;
embedding later passes different implementations to the same constructor. Doing
this from day one means there's no internal-function→injected-provider migration
to anticipate — the seam is injected from the start, so the eventual swap is one
constructor argument and call sites never change.

---

## 7. `project.yml` schema

Declarative — which connectors feed which folders, with what params, where the
payload lands, and (optional) push addressing. **Grouped by destination** (§6.2):
the top level of `raw:` is the `raw/` tree itself, folder-level settings sit once
on each block, and each source is one tight line carrying only what's unique to
it. **No `state_strategy`** (detection is the connector's own concern, §4.3) and
**no per-source `dest`** (the block you're under is the destination).

```yaml
project: client-a

raw:
  transcripts: # → raw/transcripts/
    layout: "{date:2006-01}/{source_id}.{ext}" # folder-level: stated once
    sources:
      - {
          type: readai,
          key: acme-calls,
          config: { workspace: acme },
          triggers:
            { webhook: { provider: readai, match: { workspace: acme } } },
        }

  tickets: # → raw/tickets/  (default layout)
    sources:
      - {
          type: jira,
          key: abc-board,
          config: { jql: "project = ABC AND updated >= -30d" },
        }

  references: # → raw/references/  (mixed folder)
    layout: "{title}.md" # folder-level: stated once
    sources:
      - { type: gdoc, key: arch-guide, config: { doc_id: 1AbC... } } # token
      - { type: gdoc, key: security-standards, config: { doc_id: 9XyZ... } } # token
      - { type: local, key: hand-notes, config: {
              glob: "inbox/*.md",
            }, transform: { exec: ["python", "transformers/redact_client.py"], timeout: 30s } } # hash

schedule: "0 7 * * 1-5" # OPTIONAL cron for passive freshness (§9)

output:
  format: markdown_manifest
  path: payload.md
  window: since_last_payload # or "latest" | "all"
```

Read top-to-bottom, `raw:` _is_ the `raw/` tree. A source's `transform` (string
built-in **or** `exec` object) and `triggers.webhook` stay per-source; `layout`
(and future folder defaults) live on the block. `triggers.webhook` and
`schedule` are consumed only by `serve`. The parser flattens this into the same
per-source list the engine already consumes — grouping changes authoring, not
the pipeline.

---

## 8. The run pipeline & lifecycle seams

### 8.1 Orchestration

Lives entirely in `Engine`; `Store` injected. Identical whether called by CLI,
cron, or a webhook worker — only the `(project, sources)` scope differs. The loop
is **nested by grouping level**, each level with a `begin`/`finalize` lifecycle
(§8.2) — even where a hook is a no-op today, the _structure_ is committed so
future folder/project policy has a home without a rewrite.

```
Engine.Run(ctx, project, sources?, dryRun?) -> RunReport:
    cfg = loadAndValidate(project/project.yml)   // grouped-by-folder; each source pre-resolved with (dest, layout)
    report := newRunReport(project)              // PROJECT lifecycle begins

    for folder in cfg.Folders (filtered by scope):
        fctx := folder.begin()                   // FOLDER begin — reserved: resolve transform defaults / retention (empty in v1)
        for source in folder.Sources:            // SOURCE = unit of work; NO lifecycle hook (deliberate, §8.2)
            conn := connectors.Get(source.Type); scfg := conn.ParseConfig(source.RawConfig)
            existing := store.ExistingFor(project, source.Key)   // index view, scoped by source_key
            cursor   := store.CursorFor(project, source.Key)     // opaque; token connectors only
            news, err := conn.Pull(ctx, scfg, existing, cursor)  // DETECTION lives inside Pull
            if err != nil: report.Fail(source, err); continue    // source-level isolation; run continues
            if dryRun: report.Plan(source, news); continue
            for item in news:                    // ITEM pipeline = FIXED stages (recognized, not pluggable, §8.2)
                rev  := store.NextRevision(project, item.SourceID)
                path := resolver.Resolve(project, "raw", source.Resolved, item, rev)   // §6.2
                writeFile(path, item); rawArt := store.PutRawArtifact(...source.Key, hash, occurredAt...)
                if transformFor(source, fctx) != nil:            // source transform, else folder default (fctx)
                    d, err := resolveTransformer(...).Apply(ctx, rawArt)   // built-in OR Exec
                    if err != nil: report.FailItem(source, item, err); continue  // raw kept; item-level isolation
                    writeFile(dpath, d); store.PutDerivedArtifact(...)
            if cursor.Changed(): store.SaveCursor(project, source.Key, cursor.Get())  // token connectors only
            report.Ok(source, len(news))
        folder.finalize(fctx)                    // FOLDER finalize — reserved: retention prune vs complete new state (no-op v1)

    // PROJECT finalize (active in v1): compose the manifest ONCE, after all folders
    refs := store.ArtifactsForWindow(project, cfg.Output.Window)   // POINTERS + provenance, no bodies
    payload := manifests.Get(cfg.Output.Format).Render(refs, cfg.Output)
    writePayload(project, payload); store.RecordRun(report)
    return report
```

Properties:

- **Detection is a black box to the loop** — it just calls `Pull` and writes
  whatever comes back. No strategy branching.
- **State is crash-safe by derivation.** "What's new" comes from the index (files
  written incrementally), so a crash mid-run just means the next run sees
  already-written items as "already have" and resumes — no lost cursor for
  date/hash sources. Token cursors save only after a source's items are written.
- **Failure isolation** at two levels: a `Pull` error fails that _source_; a
  transform error fails that _item_. Neither fails the project, and the manifest
  still lists everything that succeeded. **Folder batching does not change this**
  — a folder groups order/reporting/policy, never _fate_: it is not transactional,
  and one source failing doesn't roll back its siblings.
- Per-item loop → goroutine fan-out is additive later (§13).

### 8.2 Lifecycle & extension seams (the register)

Two kinds of extension exist in this system. **Interface seams** (§1 table) —
add an implementation, register it. **Lifecycle seams** — batch boundaries in
the run loop (§8.1) with `begin`/`finalize` hooks where grouped-level policy
attaches. This register records the lifecycle calls we've made — _including the
ones deliberately left absent_, so future work can tell "no seam here" (a
decision) from "nobody considered it" (an omission). It's meant to be a living
decision log: when a "recognized" seam gets a concrete feature, promote it and
note the promotion.

**Test for committing a lifecycle seam now** (both must hold, else document as
"recognized, not built"): (a) can you name a specific feature that will use it?
(b) does leaving it out force a _restructure_ later, not just a localized change?

| Level                                        | Status                          | Hook today                                         | Named future use                                                                                                | Why this call                                                                                                                        |
| -------------------------------------------- | ------------------------------- | -------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| Workspace (all projects)                     | Recognized, not built           | none                                               | cross-project run dashboard; shared API rate budget; global orphan sweep                                        | no v1 feature; wrapping the project loop later is localized, not a restructure                                                       |
| Project (one `project.yml`)                  | **Committed, active**           | manifest composed once + run recorded (`finalize`) | already in use                                                                                                  | payload-per-project is real today; it _is_ the project finalize                                                                      |
| Folder (`dest` block)                        | **Committed, hooks empty**      | `begin`/`finalize` present, no-op                  | transform defaults (resolve in `begin`); retention prune (enforce in `finalize` against the complete new state) | flat→nested _is_ a restructure; two concrete features named; empty hooks cost ~nothing                                               |
| Source (one connector)                       | **Deliberately flat — no seam** | none, on purpose                                   | —                                                                                                               | source is the atom of failure isolation; a per-source `finalize` would invite sibling-state coupling. The absence _is_ the decision. |
| Item pipeline (`pull→write→transform→index`) | Recognized as fixed             | fixed stages                                       | validation/scan stage; classify-and-route-to-dest stage                                                         | no named feature yet; adding a stage later is localized; a generic staged pipeline is speculative complexity to avoid now            |

The two committed lifecycle seams (project, folder) explain the nested loop shape
in §8.1. The two "recognized" ones (workspace, item pipeline) are intentionally
_not_ structured yet — see also §16. Source-level flatness is load-bearing: the
coding agent must not add a per-source lifecycle hook, as it's the seam most
likely to erode failure isolation.

---

## 9. Triggers & deployment modes

**One core, many trigger adapters.** Push and pull converge on `Engine.Run`; the
trigger only decides _when_ and _at what scope_.

| Trigger            | How                                                                           | Runs             | Best for                                        |
| ------------------ | ----------------------------------------------------------------------------- | ---------------- | ----------------------------------------------- |
| **CLI**            | `wiki update [PROJECT] [--source X]`                                          | in-process, sync | local, ad-hoc — the v1 path                     |
| **Scheduled**      | cron/systemd timer, or ACA scheduled job / KEDA cron → CLI or `POST /trigger` | sync or enqueued | passive freshness                               |
| **Manual remote**  | `POST /trigger {project, source?}`                                            | enqueued         | a button/curl/phone shortcut against the server |
| **Webhook (push)** | `POST /webhooks/{provider}` from Read.ai etc.                                 | enqueued         | event-driven, near-real-time                    |

**`serve` mode (async split).** A webhook must return a fast `200` (Read.ai won't
wait on a long pull+transform). So `serve` splits into:

1. **HTTP handler** — verify signature/secret, map event→`(project, source)` via
   each source's `triggers.webhook.match`, `store.Enqueue(job)` (deduped on
   `event_id`), return `200`.
2. **Worker** — `store.ClaimJob` in a loop, call `Engine.Run(scoped)`, record
   outcome. At this scale the queue is the `job` table in the same SQLite DB —
   no external broker. Swap behind `Store` later if volume demands.

**The connector doesn't change for push.** A webhook just skips the "wait for a
human" step; the connector's own `Pull` detection still finds the new item. The
event payload is a _hint_ (could let a connector fetch directly), not a
requirement — so pull and push share 100% of the ingestion path.

**Idempotency is free by construction.** Webhooks retry/duplicate, but
append-only raw + index-derived detection mean a double-fire yields no duplicate
artifact; `UNIQUE(event_id)` on enqueue is the cheap first line.

**Deployment footgun to avoid:** _one deployment, many triggers_ — don't run
local CLI against one SQLite file and a cloud server against another (state
forks). If cloud, the manual trigger becomes `POST /trigger`, sharing the
webhook's path, not a divergent local CLI.

**Recommended trigger sequence:** CLI now; scheduled when you want passive
freshness; stand up `serve` with `/trigger` + `/webhooks/*` together at cloud
move, so manual and event triggers share one route.

---

## 10. Packaging & Docker

- **CLI: no Docker.** A single static Go binary is the distribution; Docker only
  adds volume-mount/uid/gid/cred friction for a local tool.
- **`serve`: containerized.** One binary, two entrypoints (`wiki update`,
  `wiki serve`). Multi-stage Dockerfile → distroless/scratch image running
  `wiki serve`. Azure Container Apps target.
- **DB across modes:** local `serve` = SQLite on a mounted volume (single
  replica; WAL). Cloud with >1 replica = Postgres/Azure SQL behind `Store` — the
  seam makes this a config swap, not a rewrite.
- Secrets (API tokens, webhook signing keys) via env/secret store, never in the
  image or `project.yml`.

---

## 11. Engine repo layout

```
engine/
├── api/            # EXPORTED: interfaces (Connector, Transformer, ManifestWriter, Store,
│                   #   Existing, Cursor), domain structs, Registry, Engine
├── core/           # engine.go (Run), registry.go, config.go, storage_file.go,
│                   #   pathresolver.go (§6.2), exec.go (§5), manifest.go
├── store/          # sqlite/ (modernc driver, sqlc queries, migrations); Store impl
├── connectors/     # readai.go (date), jira.go (date), gdoc.go (token), local.go (hash)
├── transformers/   # docx_to_md.go, pdf_ocr_to_md.go, redact.go (built-ins)
├── manifests/      # markdown_manifest.go
├── server/         # serve.go: HTTP handlers, webhook mapping, worker loop (§9)
└── cmd/wiki/       # cobra CLI: update | plan | status | list | serve
```

Only `api/` is the contract. Each sibling of `core/` holds implementations of
one interface. New connector / manifest writer / `Store` impl = new file +
`init()`; `core/` never changes. New _external_ transformer = zero engine change.
New trigger = a handler in `server/` calling `Engine.Run`.

---

## 12. Entrypoints (cobra)

```
wiki update [PROJECT] [--source X]   # pull + write manifest (sync); all projects if omitted
wiki plan   PROJECT                  # dry run: what each source WOULD pull
wiki status PROJECT                  # per-source: last run, item counts, gdoc cursors (from Store)
wiki list                            # discovered projects
wiki serve  [--addr :8080]           # HTTP: /trigger, /webhooks/{provider}, + worker (§9)
```

All own **no logic** beyond parse → `Engine.Run` (or enqueue) → render
`RunReport`.

---

## 13. Concurrency & the Go grain

Deferred for v1 (sequential is fine) but leaning with the grain: per-source or
per-item fan-out → bounded goroutine pool, `RunReport` aggregation via
channel/mutex; `context.Context` already threads through `Pull`/`Apply` for
cancellation/timeout (required by the exec transformer, §5). `serve`'s worker is
the first real concurrency and is naturally goroutine-shaped.

---

## 14. Data sensitivity

Read.ai transcripts are **client** recordings. Parent repo is private, but be
explicit: **git-ignore** `raw/`, `derived/`, `knowledge.db`, `payload.md`. Only
`wiki/` (distilled, reviewed) is committed. Raw is reproducible input, not
artifact-of-record. Revisit per client contract.

---

## 15. Milestones (vertical slices)

- **M0 — Skeleton.** Go module + submodule; `api/` surface; `Registry`;
  config/workspace parse + deferred decode; project discovery; **`Store`
  (index + cursor + history) + SQLite + migrations**; `PathResolver`;
  `Engine.Run` shell; cobra `list`.
- **M1 — First vertical slice.** Read.ai connector (date-based `Pull` using
  `existing.Latest()`, one-to-many) → write files + index → `markdown_manifest`
  → pointer `payload.md`. `wiki update PROJECT` end to end. **Proves the spine,
  including index-derived detection with no stored state.**
- **M2 — Mixed folder.** `gdoc` connector (change-token, cursor store,
  one-to-one) + `local` connector (content-hash, no cursor) both targeting
  `references/`. **Proves detection-in-connector across methods, the cursor
  store, and many-sources-per-folder keyed by `source_key`.**
- **M3 — Built-in transform + breadth.** `docx_to_md`/`redact` compiled
  `Transformer`; derived index; manifest points to derived when present. Add
  Jira (date-based) for a second one-to-many source.
- **M4 — External transformers.** `ExecTransformer` + §5 wire protocol
  (deadlock-free streaming, ctx timeout + process-group kill, stderr capture,
  **item-level failure isolation**). Prove with a real Python transformer.
- **M5 — `plan`/`status` + polish.** Dry-run detection, per-source status,
  `RunReport` rendering, tests, first tagged engine release.
- **M6 — `serve` mode.** HTTP `/trigger` + `/webhooks/readai`, signature verify,
  `job` queue + worker, event→source mapping, idempotency; Dockerfile
  (distroless). Deploy: Azure Container Apps.

---

## 16. Non-goals (v1)

Wiki writing/merging (agent's job — never write `wiki/`); **inlining file bodies
into the payload** (it's a manifest of pointers, always); auto-detected
transforms (declared only; single decision point left for later); external
message broker (SQLite `job` table suffices); horizontal scale / Postgres (the
`Store` seam is ready, unbuilt); dynamic Go plugins (rejected — exec transformer
is the cleaner boundary); workspace-level lifecycle and a pluggable staged item
pipeline (recognized as future seams but deliberately unstructured — see the §8.2
register).

---

## 17. Language decision: Go

Chosen, reversing an earlier lean toward Python: value was expected in the
transform/LLM steps (Python's turf), but transform is **conditional and rare** —
most of the system is plumbing (connectors, index, storage, DB, CLI, server),
Go's home turf. Core seams are interfaces (idiomatic Go OCP);
submodule-as-contract gets **compile-time** enforcement; single static binary
(cgo-free via `modernc.org/sqlite`) is ideal for a reused submodule and the
container image; deferred concurrency and the `serve` worker are nearly free with
goroutines. The one place Go forced a change — dynamic transformer loading —
became the _better_ design: external transformers behind a process boundary (§5),
language-agnostic, keeping Python's format/OCR/LLM ecosystem where it's needed.

---

## 18. Testing seams

Fake `Connector`s (canned `RawContent`, no live APIs); **per-detection-method
`Pull` tests** — date-based returns only items newer than `existing.Latest()`;
token-based advances the cursor and returns the delta; local/hash skips items
whose hash is already indexed; **`Existing` view + cursor store** against a temp
SQLite; **`ManifestWriter` emits pointers, never bodies** (golden-file the
payload and assert no file content leaks in); **exec transformer** against tiny
fixture programs (echo / non-zero / hang) for success, item-level failure
isolation, stderr capture, timeout kill; **`PathResolver`** (template expansion,
semantic-date selection, `..`/absolute rejection, slugification, immutability:
revision >1 never overwrites revision 1, differing-hash collision errors);
deterministic file storage (revisions increment, raw never mutated); `Engine.Run`
with fakes + temp workspace asserting `RunReport` counts and that a `Pull`
failure fails only its source while a transform failure fails only its item;
**`serve`**: webhook signature rejection, enqueue idempotency (duplicate
`event_id`), worker claims-and-runs.

---

## 19. Open questions

1. **Read.ai access path:** REST vs. Read.ai MCP server — changes the `readai`
   connector's `Pull` (auth, pagination, "list since date") _and_ whether Read.ai
   can emit webhooks for M6.
2. **`local` source type (leaning yes):** should hand-dropped files be a
   first-class `local` (hash) source — indexed, in the manifest, uniform with
   everything else — or should the engine simply ignore files it didn't pull?
   Chosen default is `local` (keeps the invariant that every file under `raw/`
   has provenance + an index row); vetoable.
3. **Manifest richness/ordering:** default is delta (`since_last_payload`),
   grouped by `dest`, with light descriptors (title/date). Confirm that's the
   right default vs. full-index or chronological-across-sources.

---

## 20. Embeddability (recognized future direction — revisit as a checkpoint)

The CLI is the product. But silt should stay _pluggable into a larger system_
later (e.g. a chatbot backend that hosts a wiki per user, connects their Drive,
appends synced docs to that user's config, and keeps it fresh — with one-time
uploads treated as `local` untracked files). The goal for this direction is
**extension, not major refactor** — so it must be a live consideration at every
design decision, not something we rediscover after building ourselves into a
corner. This section is the standing reminder and register.

### Scope boundary (settled)

Silt **organizes and tracks the documents that feed context.** It is **not** a
context/memory/session store. Storing session or conversational context is
explicitly out of scope. It's noted here only as evidence the model is aimed
right: if it ever came, a session log is _just another source_ landing in
`raw/sessions/` (a `local`-style source), and everything silt already does —
immutable revisions, index, "what's new," manifest — would apply unchanged. That
it reduces to "point another source at a folder" is the tell; it needs no new
subsystem, so it stays deferred without risk.

### Already covered by existing seams

- **Payload consumer shape.** A backend may want structured refs (JSON) or to
  query the index directly rather than read a markdown manifest. `ManifestWriter`
  is already pluggable and `Store.ArtifactsForWindow` already returns structured
  `ArtifactRef`s — so this is a new writer or a direct call, not a change.
- **Per-tenant sync cadence / volume.** Continuous per-user sync at scale is the
  concrete thing that would justify swapping the SQLite `job` queue for a real
  broker — already a `Store`-seam swap (§9, §16).

### Recognized, not built (provider seams)

Same _kind_ as `Store`: things that currently assume local disk / a local file,
which embedding would need to come from a host-supplied provider. The provider
_seam_ is injected from day one (via the `Engine` constructor, §6.3); only the
_implementation_ is deferred — v1 ships the local-disk default, embedding passes
a different one to the same constructor.

| Seam           | v1 implementation                                      | Embedded implementation                                                                   | Kept swappable by                                                  |
| -------------- | ------------------------------------------------------ | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| `ConfigSource` | reads a `project.yml` file at a path                   | config generated per-user, likely a DB row / host store, many tenants, concurrent writers | injected `config` provider + `config.Load` chokepoint (§6.3)       |
| `BlobStore`    | `raw/`+`derived/` as local-FS paths via `PathResolver` | per-tenant blob content in object storage (prefixes/buckets), across backend instances    | injected `blobs` provider + `blobs.Write`/`Read` chokepoint (§6.3) |

These pass the §8.2 seam test (a named feature — embedding; and retrofitting
storage/config abstractions after local-FS assumptions have scattered is a
restructure, not a localized change). Because the seam is injected from the
start, "swap the implementation" is one constructor argument and call sites never
change — so there is no internal-to-injected migration to plan for, only a new
implementation to write when embedding actually arrives.

### The defining lens (for future decisions)

When silt is embedded, the host likely owns _identity_ (who the user is) and may
own _storage_ (the bytes). The recurring question for any new seam is therefore:
**does silt insist on owning this, or can it delegate to a host?** Blob storage
and config already answer "delegable" (hence the seams above). Identity/tenancy
we haven't needed yet — but any feature that hardcodes "a project is a
hand-managed folder on my disk" should be viewed as potentially closing the
embedding door, and reconsidered against this lens before it lands.
