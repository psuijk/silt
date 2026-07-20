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
file in an organized `raw/` tree — optionally running a **deterministic,
non-interpretive** transform on the way in when an item needs it (format
conversion / OCR to make it readable, or redaction) — and writes a manifest that
**points the coding agent at what's new/changed**. The agent then opens those files
itself and merges them into an evolving "karpathy-style" wiki; interpretation
happens only at that merge, never in the transform.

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
| Invocation / triggers / UIs                     | `Engine` + adapters | writing a new adapter over the engine API — trigger (CLI, cron, webhook), UI transport (Connect), or agent surface (MCP); §9, 0009–0011 |

Note there is **no separate change-detection abstraction** — see §4.3 for why it
folded into `Connector`.

A **second class** of extension complements this table: **lifecycle seams** —
batch boundaries in the run loop (project, folder, …) with `begin`/`finalize`
hooks where grouped-level policy attaches. These are registered in §8.2,
_including seams deliberately left absent_, so the growth path stays on record.

---

## 2. Topology: a standalone app pointed at vaults

Silt ships as a **standalone app** (engine + UI) in a **monorepo**, with the
engine kept as its **own Go module** inside it so it stays independently importable
for the embed direction (§20). It is **not** a submodule of any KB. (See ADR 0006.)

The app is **pointed at** vaults; it does not live inside them. A **vault** is a
silt-agnostic, Obsidian-style knowledge base:

```
my-vault/                        # a vault the app is pointed at (silt-agnostic)
├── CLAUDE.md                    # the LLM's ingestion/workflow rules  (vault-owned)
├── silt.md                      # pointer: vault ID + how to reach the engine  (added by `silt init`)
├── transformers/                # OPTIONAL external transformer programs — any language (interim home; §5)
│   └── redact_client.py
├── raw/                         # source documents silt writes here — the ingestion input
│   ├── transcripts/2026-07/mtg-abc.vtt
│   └── references/architecture-guide.md
└── wiki/                        # the AI-written knowledge base — engine NEVER writes here
    ├── index.md
    ├── log.md
    ├── concepts/
    └── entities/
```

Every part of a vault makes sense **without** silt — you could hand-drop files
into `raw/` and run the LLM yourself. Silt is an optional automation layer that
populates `raw/` and hands the LLM a payload saying what changed. The only
silt-aware file is `silt.md` (coupling config, not engine state); a vault holds
**no** `project.yml`, `workspace.yml`, `knowledge.db`, or `derived/`.

### The engine owns its DB

The engine owns **one central DB** (behind `Store`, §6), living with the app
install — **not** inside any vault. It holds: the **registry** of vaults (which
exist + their locations); the per-project **source config** (`project.yml` is
engine-owned config, its file form demoted to an import/export representation); and
per-project operational state (index, cursors, ingestion watermark, run history,
job queue). A project's external transformer programs, if any, live in the vault's
`transformers/` for now — a pragmatic interim home, easy to relocate later (§5).
Content stays on the filesystem under each vault's `raw/`; the DB stores only the
_index_ to it (§6). (See ADR 0006.)

### The engine API contract

The engine's exported Go API is a **versioned contract**. Keep the exported surface
(the §4 interfaces) small and stable; because Go interfaces are compile-time
checked, breaking it is a **build error for consumers**, not a runtime surprise.
Within the monorepo the engine is its own module (semver + tags), so the embed
direction (§20) keeps a clean, independently-versioned surface.

---

## 3. Domain model

Plain structs; persistence lives behind `Store` (§6), so the model is
storage-agnostic.

- **`Vault`** (registry entry) — a registered vault: `ID`, `Location` (the path the
  engine writes `raw/` into and reads from), plus its source config. The engine's
  registry of these replaces `workspace.yml` (0006).
- **`RawArtifact`** — one immutable **ingestion-input** file (the `raw/` file: the
  transform output when a source transforms, else the fetched file itself).
  `SourceKey` (which source owns it), `SourceType`, `SourceID`, `Revision`
  (monotonic per `SourceID`), `Seq` (monotonic index sequence — the ingestion
  watermark key, §6.1 / 0011), `FetchedAt`, `OccurredAt?` (semantic timestamp for
  date-based sources), `NativeMIME`, `ContentHash` (hash of the **source
  (pre-transform) bytes** — the detection key; for a non-transformed source, the
  file itself), `PayloadPath` (the `raw/` file on disk), `Metadata`. **Immutable &
  append-only** — an edited doc writes a _new_ revision, never mutates one.
- **`SourceCache`** (optional) — the retained **pre-transform** source bytes for a
  transformed artifact, kept **engine-side** for re-transform-without-re-fetch and
  audit (retention policy, §6.2). Ties to its `RawArtifact` plus `Transformer` and
  the cache blob `Path`. **Not used for detection** (that is
  `RawArtifact.ContentHash`); there is no downstream `derived/` layer (0007).
- **`ArtifactRef`** — what the payload is built from: `SourceKey`, `SourceType`,
  `Path` (the `raw/` file — the manifest always points here), `Title?`,
  `OccurredAt?`, `FetchedAt`, `Revision`. **Metadata + pointer only — never the
  file body.** This is the whole reason the payload can be a manifest: it's
  assembled from index rows, not content.
- **`Existing`** (interface, §4.1) — a read-only view the engine hands a
  connector over _its own_ already-indexed artifacts, so the connector can
  decide what's new: `Latest() (time.Time, bool)`, `HasHash(h) bool`,
  `Has(sourceID) bool`. Scoped by `SourceKey`.
- **`Cursor`** (interface, §4.1) — get/set one opaque string, persisted by the
  engine. **Only connectors whose "what's new" can't be derived from `Existing`
  touch it** (see §4.3).
- **`ProjectConfig` / `SourceConfig`** — parsed & validated project config
  (`project.yml` is its engine-owned import/export form; §7, 0006).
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

### 4.2 Transformer — _knows the format/reshape_ (deterministic, conditional, usually skipped, exec-capable)

Default path is `pull → raw → payload pointer` with **no transform**. Fires only
when a source declares one: unreadable format (binary `.docx`, image-only PDF) or
deliberate reshape (redaction). It runs on the way **into** `raw/` — the transform
output *is* the `raw/` file (§8.1 / 0007). One Go interface:

```go
type Transformer interface {
    Name() string
    // Apply runs on the fetched (pre-transform) content and returns the
    // ingestion-input bytes written to raw/. Deterministic: same input +
    // transformer version → same output. Never interprets or summarizes.
    Apply(ctx, fetched RawContent) (RawContent, error)
}
```

**Transform is deterministic and non-interpretive** — it reshapes (format/OCR) or
redacts, but never summarizes or interprets; interpretation is ingestion's sole job
(0007). Otherwise `raw/` would be a summary and ingestion would summarize a summary.

Two implementation kinds:

1. **Built-in** — compiled in (`docx_to_md`, `pdf_ocr_to_md`, `redact`).
2. **External (`ExecTransformer`)** — shells out to an arbitrary program per the
   wire protocol (§5). Any language, so format/OCR work stays in Python while the
   engine stays a lean Go binary.

Both satisfy `Transformer`; config picks which (§7). **v1 trigger is DECLARED**
(no auto-detect); one decision point leaves room for a future `Detect()`.

**Failure isolation:** a transform failure (non-zero exit, timeout, bad output) is
recorded against **that item**. Because transform runs _before_ the `raw/` write, a
failure leaves **no `raw/` artifact** — the item is simply absent from the manifest
— and the run continues; other items and sources are unaffected, and it never fails
the project. Because the fetched bytes are cached first (§6.2 / 0007), a re-run
after fixing the transformer regenerates `raw/` from the cache with **no re-fetch**
(a cache-off source re-fetches).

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
`raw/`, with light descriptors (title, date, provenance) pulled from the index. It
**never loads or concatenates file bodies** — the coding agent opens the files
itself at the listed paths. `refs` comes straight from `Store.ArtifactsForWindow`
(index rows), so the writer never sees content. The writer also emits a short
**self-describing preamble** — "how to read this payload" — so the read-contract
travels with the payload and versions in lockstep with the format (0008); a
consumer needs no out-of-band spec. Example output:

```
# payload — client-a — 2026-07-17
# (preamble: how to read this manifest — open each raw/ path and merge per your CLAUDE.md)
New/changed since last ingestion (3):

## transcripts
- raw/transcripts/2026-07/mtg-abc.vtt   — "ACME weekly sync", 2026-07-14
- raw/transcripts/2026-07/mtg-def.vtt   — "ACME arch review", 2026-07-16

## references
- raw/references/architecture-guide.md  — "Architecture guide", updated 2026-07-15
```

Default window is `since_last_ingestion` (a delta worklog; the watermark advances
on ingestion ack, not on run — 0011); `latest`/`all` give a full index instead
(§7). One built-in writer (`markdown_manifest`, which emits the preamble);
registered so alternate formats (e.g. JSON, with an equivalent self-descriptor) are
additive.

### 4.5 Store — _knows persistence_

Everything durable is behind one interface so SQLite→Postgres is an adapter swap.
**Content files are NOT here — they stay on disk; the store holds the index,
cursors, the ingestion watermark, run history, and the job queue.** (The vault
registry and source config live behind the injected `config` provider, §6.3; Store
holds per-project operational state.)

```go
type Store interface {
    // per-source views for detection (§4.1) — scoped by source_key
    ExistingFor(project, sourceKey string) (Existing, error)
    CursorFor(project, sourceKey string) (Cursor, error)   // opaque; only token connectors use it
    SaveCursor(project, sourceKey, token string) error
    // artifact index (files live on disk; rows point to them)
    NextRevision(project, sourceID string) (int, error)
    PutRawArtifact(a RawArtifact) error
    PutSourceCache(c SourceCache) error                    // OPTIONAL pre-transform cache (0007)
    ArtifactsForWindow(project string, w Window) ([]ArtifactRef, error)  // pointers, not bodies; since_last_ingestion uses the watermark
    // run history + ingestion watermark (0011)
    RecordRun(r RunReport) error
    LastIngested(project string) (Seq, error)              // consumption watermark (0011)
    AdvanceIngested(project string, upTo Seq) error        // called on ingestion ACK (0011)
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

**DB stores the _index_, not content.** Content files live on disk under each
vault's `raw/` (and the engine-side source cache, §6.2); DB rows carry
`payload_path` + `content_hash`. This keeps the DB small and makes the queryable
things (latest-per-source, window selection, dedupe) actual queries. The DB lives
with the **app install**, not in any vault (0006).

Note what's **absent** for _detection_: no per-source detection watermark and no
separate hashes table — "what's new" is derived from `raw_artifact` rows filtered
by `source_key` (§4.3), where `content_hash` holds the **source (pre-transform)
hash**. Persisted state is small: the opaque `cursor` for token connectors (§4.3),
and the per-project **ingestion watermark** for the consumption window (0011) — the
latter records how far a downstream LLM has _ingested_, which is not derivable and
so is stored.

Rough schema (SQLite):

```
project(id, location, config_json, created_at)     -- the vault registry (replaces workspace.yml)
cursor(project, source_key, token, updated_at,
       PRIMARY KEY(project, source_key))          -- ONLY token connectors write here
raw_artifact(id INTEGER PRIMARY KEY,               -- id doubles as the monotonic Seq (0011)
             project, source_key, source_type, source_id, revision,
             fetched_at, occurred_at, mime, content_hash, payload_path, metadata_json,
             UNIQUE(project, source_id, revision))
source_cache(raw_artifact_id, transformer, path, created_at)  -- OPTIONAL pre-transform cache (re-transform/audit)
ingest_watermark(project, seq, updated_at, PRIMARY KEY(project))  -- last-ingested Seq (0011); advanced on ACK
run(id, project, trigger, started_at, finished_at, status, report_json)
job(id, project, source_key NULL, event_id NULL UNIQUE, status, enqueued_at,
    claimed_at NULL, attempts)        -- UNIQUE(event_id) gives webhook idempotency
```

`source_key` on `raw_artifact` is what lets several sources share one folder and
stay disentangled (§6.2); `id` doubles as the monotonic ingestion sequence that
`ingest_watermark.seq` points into (0011). Go specifics: `database/sql` +
**`modernc.org/sqlite`** (pure-Go, **no cgo** — preserves the static binary),
**`sqlc`** for type-safe queries, **`goose`** (or embedded SQL) for migrations.
The `.db` lives with the app install; migrations run on startup.

### 6.2 Filesystem layout & path resolution

Where a file lands under `raw/` is **config-driven, resolved by the storage
layer** — not the connector, not the transformer. (Layout can't live in a
transformer: transform is rare/optional, so most artifacts never touch one, and the
`raw/` path must resolve for every artifact regardless — a storage/config concern,
not a transformer one.)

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

Folder-level settings (`layout`, and per-folder transform defaults / **cache
retention** — 0007) are stated **once** on the block and apply to every source in
it, overridable per source where it makes sense. `layout`:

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
  the vault's `raw/`.

The optional pre-transform **source cache** (§4.2 / 0007), when kept, uses the same
resolver against an **engine-side** cache base — never inside the vault.

### 6.3 Storage & config chokepoints (v1 discipline)

**Every blob write goes through one internal function; every config read _and
write_ goes through one internal door.** Not interfaces, not registries — just a
single door each. `blobs.Write(path, data)` wraps the filesystem; the `config`
provider has both a **read** half (`config.Load(project)`) and a **write** half
(`config.Save` — add/remove a source), because the UI edits config now (0009).
Config is **engine-owned** (0006): the v1 provider reads/writes the engine's store,
with `project.yml` as an import/export representation rather than a live vault file.
Nothing else in the codebase touches the filesystem for blobs, or the config store,
directly.

This costs almost nothing now and is the difference between extension and rewrite
later (§20). The assumption "blobs live on local disk / config comes from the local
engine store" then exists in exactly _one_ place, so swapping in object storage or a
hosted config provider is changing one function body, not hunting fifty call sites. The
failure mode this prevents is not a wrong abstraction — it's the same syscall
memorized across the code, which is what turns a provider swap into a refactor.
Applies equally to blob _reads_ (transform inputs, re-derivation) and to the
`.state`/cursor path if any file access remains outside `Store`.

**Inject these the same way as `Store`.** `Engine` already receives `Store` and
the registries by construction (§4.6); the `blobs` and `config` providers go in
that same constructor (and a future auth provider for cloud, 0009, injects the same
way). Their v1 implementations are the local-disk defaults;
embedding later passes different implementations to the same constructor. Doing
this from day one means there's no internal-function→injected-provider migration
to anticipate — the seam is injected from the start, so the eventual swap is one
constructor argument and call sites never change.

---

## 7. `project.yml` schema

Declarative — which connectors feed which folders, with what params, how the
payload is composed, and (optional) push addressing. This is the **import/export
form** of the engine-owned config (0006); its live home is the engine store (§6.3).
**Grouped by destination** (§6.2):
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
  format: markdown_manifest        # payload composed ON DEMAND (0011), not written per run
  window: since_last_ingestion     # or "latest" | "all"
  # path: payload.md               # OPTIONAL: also materialize a copy here
```

Read top-to-bottom, `raw:` _is_ the `raw/` tree. A source's `transform` (string
built-in **or** `exec` object) and `triggers.webhook` stay per-source; `layout`
(and folder defaults like cache retention, 0007) live on the block. `triggers.webhook` and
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
                rev     := store.NextRevision(project, item.SourceID)
                content := item                                  // fetched (pre-transform) bytes
                if t := transformFor(source, fctx); t != nil:    // source transform, else folder default (fctx)
                    if retain(source, fctx): cacheFetched(source, item, rev)  // cache pre-transform bytes FIRST (§6.2/0007)
                    content, err = resolveTransformer(t).Apply(ctx, item)     // built-in OR Exec — deterministic (0007)
                    if err != nil: report.FailItem(source, item, err); continue  // no raw/ written; fetched cached; item-level isolation
                path := resolver.Resolve(project, "raw", source.Resolved, item, rev)   // §6.2
                writeFile(path, content)                          // content = transform output, else fetched bytes
                store.PutRawArtifact(...source.Key, srcHash=hash(item), occurredAt...)  // content_hash = SOURCE bytes (0007)
            if cursor.Changed(): store.SaveCursor(project, source.Key, cursor.Get())  // token connectors only
            report.Ok(source, len(news))
        folder.finalize(fctx)                    // FOLDER finalize — reserved: retention prune vs complete new state (no-op v1)

    // PROJECT finalize (active in v1): record the run. The payload is NOT written
    // per run — it is composed ON DEMAND from the index (delta since the ingestion
    // watermark) by the consumption API, so nothing piles up (0011).
    store.RecordRun(report)
    return report

// Consumption (0011), on the agent's request — NOT part of Run:
//   pending_status(project)     -> count/summary of rows where seq > ingest_watermark
//   get_payload(project)        -> manifests.Get(fmt).Render(ArtifactsForWindow(project, since_ingestion), cfg)
//   ack_ingested(project, upTo) -> store.AdvanceIngested(project, upTo)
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
| Cross-project (all vaults)                   | Registry built; hooks not       | none (registry drives `update-all`, 0006)          | cross-project run dashboard; shared API rate budget; global orphan sweep                                        | the engine **registry** exists now (0006) and `update-all` loops it; the lifecycle _hooks_ (dashboard/budget/sweep) remain localized to add later |
| Project (one vault)                          | **Committed, active**           | run recorded (`finalize`); payload composed on demand (0011) | already in use                                                                                     | run-recording per project _is_ the project finalize; the payload is no longer composed here (0011)                                    |
| Folder (`dest` block)                        | **Committed, hooks empty**      | `begin`/`finalize` present, no-op                  | transform defaults + **cache retention** keep/drop (resolve in `begin`, 0007); retention _prune_ of old artifacts (in `finalize` vs. the complete new state) | flat→nested _is_ a restructure; concrete features named; empty hooks cost ~nothing                       |
| Source (one connector)                       | **Deliberately flat — no seam** | none, on purpose                                   | —                                                                                                               | source is the atom of failure isolation; a per-source `finalize` would invite sibling-state coupling. The absence _is_ the decision. |
| Item pipeline (`pull→cache→transform→write raw→index`) | Recognized as fixed   | fixed stages                                       | validation/scan stage; classify-and-route-to-dest stage                                                         | no named feature yet; adding a stage later is localized; a generic staged pipeline is speculative complexity to avoid now            |

The two committed lifecycle seams (project, folder) explain the nested loop shape
in §8.1. The cross-project **registry** now exists (0006, drives `update-all`), but
its lifecycle _hooks_ and the item pipeline are intentionally _not_ structured yet —
see also §16. Source-level flatness is load-bearing: the
coding agent must not add a per-source lifecycle hook, as it's the seam most
likely to erode failure isolation.

---

## 9. Triggers & deployment modes

**One core, many adapters.** Triggers (push/pull) converge on `Engine.Run`; UIs and
the agent surface sit on the broader engine API. An adapter only decides _who
calls_, _when_, and _at what scope_. `serve` hosts them together: the **Connect
API** (UI — read/query, config-write, trigger; §4.5/6.3, 0010), the **MCP server**
(agent — `pending`/`payload`/`ack`; 0011), and the webhook/worker path below.

| Trigger / caller   | How                                                                           | Runs             | Best for                                        |
| ------------------ | ----------------------------------------------------------------------------- | ---------------- | ----------------------------------------------- |
| **CLI**            | `silt update [PROJECT] [--source X]`                                          | in-process, sync | local, ad-hoc — the v1 path                     |
| **UI**             | Connect API (web / native shell / extension) → engine API                     | sync or enqueued | manage sources, trigger, view status (§4.5, 0009) |
| **Agent (MCP)**    | `silt_pending_status` / `silt_get_payload` / `silt_ack_ingested`               | in-process       | the ingesting LLM consuming payloads (0011)     |
| **Scheduled**      | cron/systemd timer, or ACA scheduled job / KEDA cron → CLI or `POST /trigger` | sync or enqueued | passive freshness                               |
| **Manual remote**  | `POST /trigger {project, source?}`                                            | enqueued         | a button/curl/phone shortcut against the server |
| **Webhook (push)** | `POST /webhooks/{provider}` from Read.ai etc.                                 | enqueued         | event-driven, near-real-time                    |

**The webhook async split (within `serve`).** A webhook must return a fast `200`
(Read.ai won't wait on a long pull+transform). So the webhook path splits into:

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

**Recommended sequence:** CLI first; then **`serve` with the Connect API + MCP**
early, because the local UI (native shell, 0009) and the ingesting agent (0011)
depend on it; scheduled runs when you want passive freshness; the `/webhooks/*` +
worker path last, at the cloud move, sharing the same `serve` process and route as
`/trigger`.

---

## 10. Packaging & Docker

- **CLI: no Docker.** A single static Go binary is the distribution; Docker only
  adds volume-mount/uid/gid/cred friction for a local tool.
- **Native app: a thin shell over `serve`.** The local UI is a native window
  (Tauri / Electron / webview — 0009) that spawns `silt serve` on localhost and
  loads the web UI against it: native locally, the **same Connect API** as cloud.
- **`serve`: containerized.** One binary, multiple entrypoints (`silt update`,
  `silt serve`); `serve` hosts the Connect API, the MCP server, and the
  webhook/worker path. Multi-stage Dockerfile → distroless/scratch image running
  `silt serve`. Azure Container Apps target.
- **DB across modes:** local (CLI + native app + local `serve`) = one SQLite DB
  with the app install (single writer; WAL). Cloud with >1 replica = Postgres/Azure
  SQL behind `Store` — the seam makes this a config swap, not a rewrite.
- Secrets (API tokens, webhook signing keys) via env/secret store, never in the
  image or `project.yml`.

---

## 11. Repo layout (monorepo)

```
silt/                    # monorepo
├── engine/              # Go MODULE — the reusable LIBRARY only. No server, no CLI.
│   ├── api/             # EXPORTED: interfaces (Connector, Transformer, ManifestWriter, Store,
│   │                    #   Existing, Cursor), domain structs, Registry, Engine — the contract
│   ├── core/            # engine.go (Run), registry.go, pathresolver.go (§6.2), exec.go (§5), manifest.go
│   ├── store/           # sqlite/ (modernc driver, sqlc queries, migrations); Store impl
│   ├── providers/       # blobs + config providers (local-disk / engine-store defaults, §6.3)
│   ├── connectors/      # readai.go (date), jira.go (date), gdoc.go (token), local.go (hash)
│   ├── transformers/    # docx_to_md.go, pdf_ocr_to_md.go, redact.go (built-ins)
│   └── manifests/       # markdown_manifest.go (self-describing, 0008)
├── cmd/silt/            # Go BINARY — CLI + `serve` (Connect API + MCP + webhook mapping + worker);
│                        #   imports engine. `silt serve` IS the go server. (§9, 0010/0011)
└── apps/                # ALL frontends (Connect clients; never import engine)
    ├── web/             # web UI
    ├── desktop/         # native shell (Tauri/Electron/webview) — spawns `silt serve`, loads apps/web (0009)
    └── extension/       # browser extension: add a Drive/SharePoint doc to a vault's sources
```

Only `engine/api/` is the contract, and `engine/` is a pure Go **library module** —
the server and CLI live in `cmd/silt/`, not inside it — so an embedder imports the
engine and drags along no server (§2, §20). Each package under `engine/` (besides
`api/` and `core/`) holds implementations of one interface: new connector / manifest
writer / `Store` impl = new file + `init()`; `core/` never changes. New _external_
transformer = zero engine change. New adapter (trigger, Connect method, MCP tool) =
a handler in `cmd/silt/` over the engine API. The `apps/` frontends are Connect
**clients** — they never import engine internals, only the API contract.

---

## 12. Entrypoints (cobra)

```
silt init   PATH [--name N]          # register a vault at PATH + scaffold (silt.md, CLAUDE.md stub) (0006/0011)
silt update [PROJECT] [--source X]   # pull → write raw/ + index (sync); ALL registered vaults if omitted
silt plan   PROJECT                  # dry run: what each source WOULD pull
silt status PROJECT                  # per-source: last run, item counts, gdoc cursors, ingestion watermark (from Store)
silt list                            # registered vaults (from the engine registry)
silt serve  [--addr :8080]           # Connect API + MCP server + /webhooks/{provider} + worker (§9)
```

All own **no logic** beyond parse → engine API (`Engine.Run`, registry ops, or
enqueue) → render `RunReport`. `update` with no project loops the registry (§9).

---

## 13. Concurrency & the Go grain

Deferred for v1 (sequential is fine) but leaning with the grain: per-source or
per-item fan-out → bounded goroutine pool, `RunReport` aggregation via
channel/mutex; `context.Context` already threads through `Pull`/`Apply` for
cancellation/timeout (required by the exec transformer, §5). `serve`'s worker is
the first real concurrency and is naturally goroutine-shaped.

---

## 14. Data sensitivity

Read.ai transcripts are **client** recordings, so `raw/` (and any engine-side
**source cache** of pre-transform bytes) is sensitive. Silt no longer assumes a
vault is a git repo — the engine does not colocate with vaults (§2). Guidance:

- If a vault **is** under version control, **git-ignore `raw/`** — it's
  reproducible input, not artifact-of-record; only `wiki/` (distilled, reviewed) is
  committed. Silt does not depend on this being done.
- The engine's **DB** and **source cache** live with the app install and hold the
  index and cached client content; protect them like any store of client data
  (disk encryption / access control). Back up only the **durable** half — registry
  + config (§6.1) — not the reproducible cache.
- Payloads are computed on demand (0011), not a committed artifact; if one is
  delivered into a vault, treat it as sensitive too.
- Revisit per client contract.

---

## 15. Milestones (vertical slices)

- **M0 — Skeleton.** Monorepo (`engine/` library module + `cmd/silt`); `api/`
  surface; `Registry`; config parse (engine-owned) + **vault registry**; **`Store`
  (index + cursor + ingestion watermark + history + registry) + SQLite (monotonic
  `seq`) + migrations**; `PathResolver`; `Engine.Run` shell; `silt init` /
  `silt list`.
- **M1 — First vertical slice.** Read.ai connector (date-based `Pull` using
  `existing.Latest()`, one-to-many) → write `raw/` + index → self-describing
  `markdown_manifest` composed on demand → `silt update PROJECT` end to end.
  **Proves the spine, including index-derived detection with no stored state.**
- **M2 — Mixed folder.** `gdoc` connector (change-token, cursor store, one-to-one)
  + `local` connector (content-hash, no cursor) both targeting `references/`.
  **Proves detection-in-connector across methods, the cursor store, and
  many-sources-per-folder keyed by `source_key`.**
- **M3 — Connect API + config-write.** `silt serve` hosting the Connect API (0010):
  read/query (list vaults/sources/artifacts, `status`), **config-write** (add/remove
  a source — the `config` provider's write half), trigger. **The UI's backend;
  proves the engine API surface.**
- **M4 — Local UI (native shell).** `apps/web` + `apps/desktop` (native shell over
  `silt serve`, 0009): add sources, trigger updates, view materialized status.
  **Local-first; the management surface for remote sources.**
- **M5 — Consumption protocol (MCP).** MCP server (`silt_pending_status` /
  `silt_get_payload` / `silt_ack_ingested`, 0011); watermark advances on ack;
  `silt init` writes `silt.md` + wires the MCP server; `CLAUDE.md`
  check-on-interaction. **Proves 0011 end to end with an ingesting agent.**
- **M6 — Built-in transforms + breadth.** `docx_to_md`/`redact` compiled
  `Transformer` (deterministic, into `raw/`; optional engine-side source cache,
  0007). Add Jira (date-based) for a second one-to-many source.
- **M7 — External transformers.** `ExecTransformer` + §5 wire protocol
  (deadlock-free streaming, ctx timeout + process-group kill, stderr capture,
  **item-level failure isolation**). Prove with a real Python transformer.
- **M8 — Polish + first release.** `plan` dry-run detection, richer `status` (incl.
  ingestion watermark), `RunReport` rendering, tests, first tagged engine release +
  `apps` packaging.
- **M9 — Webhooks + async worker.** `serve` webhook path: `/webhooks/readai`,
  signature verify, `job` queue + worker, event→source mapping, idempotency;
  Dockerfile (distroless). Deploy: Azure Container Apps. **Last.**

---

## 16. Non-goals (v1)

Wiki writing/merging (agent's job — never write `wiki/`); **inlining file bodies
into the payload** (it's a manifest of pointers, always); auto-detected
transforms (declared only; single decision point left for later); external
message broker (SQLite `job` table suffices); horizontal scale / Postgres (the
`Store` seam is ready, unbuilt); auth / multi-tenant identity (deferred to the
cloud/`serve` boundary, 0009); dynamic Go plugins (rejected — exec transformer is
the cleaner boundary); cross-project lifecycle hooks and a pluggable staged item
pipeline (recognized as future seams but deliberately unstructured — see the §8.2
register).

---

## 17. Language decision: Go

Chosen, reversing an earlier lean toward Python: value was expected in the
transform/LLM steps (Python's turf), but transform is **conditional and rare** —
most of the system is plumbing (connectors, index, storage, DB, CLI, server),
Go's home turf. Core seams are interfaces (idiomatic Go OCP);
module-as-contract gets **compile-time** enforcement; single static binary
(cgo-free via `modernc.org/sqlite`) is ideal for a reused module and the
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
with fakes + a temp vault and DB asserting `RunReport` counts and that a `Pull`
failure fails only its source while a transform failure fails only its item;
**config-write** (add/remove source round-trips through the `config` provider);
**ingestion watermark** (pending = `seq > watermark`; `ack` advances it; a re-fetched
revision reappears as pending, 0011); **Connect + MCP handlers** exercised over
engine fakes; **webhooks**: signature rejection, enqueue idempotency (duplicate
`event_id`), worker claims-and-runs.

---

## 19. Open questions

1. **Read.ai access path:** REST vs. Read.ai MCP server — changes the `readai`
   connector's `Pull` (auth, pagination, "list since date") _and_ whether Read.ai
   can emit webhooks for M9.
2. **Manifest richness/ordering:** default is delta (`since_last_ingestion`),
   grouped by `dest`, with light descriptors (title/date). Confirm that's the right
   default vs. full-index or chronological-across-sources.
3. **Native shell tech:** Tauri vs. Electron vs. a minimal webview for
   `apps/desktop` — deferred implementation choice (0009); all wrap the same web UI
   over the Connect API.
4. **External transformer program home:** interim `vault/transformers/`; revisit
   when transforms land (M6/M7) — likely relocate engine-side once the vault stays
   fully silt-agnostic.

---

## 20. Embeddability (recognized future direction — revisit as a checkpoint)

The app (CLI + local UI) is the product. But silt should stay _pluggable into a
larger system_ later (e.g. a chatbot backend that hosts a wiki per user, connects
their Drive, appends synced docs to that user's config, and keeps it fresh — with
one-time uploads treated as `local` files). The goal for this direction is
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
- **Payload consumption + ingestion tracking.** The `last_ingested` watermark rides
  the `Store` seam (per-tenant Postgres), and `pending`/`get_payload`/`ack` ride the
  API-adapter seam (Connect or MCP). `silt.md` is the only local-specific piece, and
  it is the _delegate-to-host_ one: embedded, the host supplies the vault ID (0011).

### Recognized, not built (provider seams)

Same _kind_ as `Store`: things that currently assume local disk / a local file,
which embedding would need to come from a host-supplied provider. The provider
_seam_ is injected from day one (via the `Engine` constructor, §6.3); only the
_implementation_ is deferred — v1 ships the local-disk default, embedding passes
a different one to the same constructor.

| Seam           | v1 implementation                                      | Embedded implementation                                                                   | Kept swappable by                                                  |
| -------------- | ------------------------------------------------------ | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| `ConfigSource` | reads/writes the local engine store (`project.yml` = import/export) | config generated per-user, a DB row / host store, many tenants, concurrent writers | injected `config` provider + `config.Load`/`Save` chokepoint (§6.3) |
| `BlobStore`    | vault `raw/` + engine-side source cache via `PathResolver`         | per-tenant blob content in object storage (prefixes/buckets), across backend instances    | injected `blobs` provider + `blobs.Write`/`Read` chokepoint (§6.3) |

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
and config already answer "delegable" (hence the seams above); consumption/ack
delegates too (0011). Identity/tenancy we haven't needed yet — auth, deferred to the
cloud/`serve` boundary (0009), is exactly that identity piece. Any feature that
hardcodes "a project is a hand-managed folder on my disk" should be viewed as
potentially closing the embedding door, and reconsidered against this lens before it
lands.
