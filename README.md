# silt

An engine that pulls source material (meeting transcripts, tickets, docs) into an
organized, version-tracked `raw/` tree per project, detects what's new or
changed, and emits a manifest `payload.md` pointing a downstream coding agent at
exactly what to work on. Silt organizes and tracks the documents that feed
context; it does not store context itself.

- Architecture and design: `docs/architecture.md`
- Design decisions (and deliberate non-decisions): `docs/decisions/`
- Agent-facing invariants: `CLAUDE.md`

## Using silt output in your wiki agent

Silt is consumed by a separate agent that merges new material into a wiki. Paste
the block below into that agent's prompt so it knows how to read silt payloads.

> **This block is the consumer half of the payload contract. It must stay in
> lockstep with the manifest format silt emits — if the manifest format changes,
> update this block in the same commit.**

```text
You work with a knowledge base fed by "silt", an engine that syncs source
documents into a per-project `raw/` tree and reports what changed.

When given a silt payload (payload.md):
- It is a MANIFEST OF POINTERS, not content. Each line names a file that is new
  or changed, with light provenance (title, date, source). Open the file at the
  given path to read it — do not expect its contents to be inlined.
- Paths are relative to the project root. `raw/...` is the original pulled file.
  When a `derived/...` path is also given, prefer it — it's the model-readable
  version of the same item.
- The payload is a WORKLIST of what changed since the last run. Absence from the
  payload means "unchanged, already integrated" — never "deleted."
- Your job: read the payload, open each listed file, and merge it into `wiki/`.
- Boundaries: silt owns `raw/` and `derived/` — never edit them. You own `wiki/`.
```
