# MIGRATION.md — one-time doc split (DORMANT — do not run unless explicitly asked)

**This is not a standing instruction.** Do nothing with this file during normal
work. Execute it only when the user explicitly says to split the docs. Its final
step deletes it.

## Goal

Split the monolithic `docs/architecture.md` into stability-tiered files **without
losing any content or rationale**. This is a mechanical relocation, not a rewrite.

## Hard rules

1. **Copy prose verbatim.** Do not summarize, paraphrase, condense, or "improve"
   any sentence. The only permitted edits are (a) heading levels and (b)
   cross-reference syntax (rule 3).
2. **Do not drop parentheticals or asides.** The rationale in parentheses and
   flagged tradeoffs are the highest-value content; they move intact.
3. **Convert section-number references to filename + heading anchors.** e.g.
   "§8.2" → "`runtime.md` (Lifecycle seams)", "§4.4" → "`interfaces.md`
   (ManifestWriter)". Build the substitution table first by scanning every `§`
   reference, then apply it across all files.
4. **Duplicate shared connective sentences.** If a sentence sits between two
   sections and supports both, copy it into both destinations rather than
   orphaning it. (Flag these as you find them.)
5. **Account for every source section.** After the split, verify no section of
   the original is missing from the new set and no `§`-style reference remains.

## Target layout

```
docs/
├── README.md          # NEW: the map — one line per doc, "read X when doing Y"
├── architecture.md    # trimmed to the spine/overview (Tier 1); detail moves out
├── seams.md           # Tier 1: the OCP seam table + lifecycle register + embeddability
├── decisions/         # already exists — leave as is
├── interfaces.md      # Tier 2: the core interface contracts (Connector, Transformer,
│                      #         ManifestWriter, Store, Existing, Cursor)
├── config.md          # Tier 2: project.yml schema + storage layout + path resolution + chokepoints
├── runtime.md         # Tier 2: run pipeline, lifecycle, triggers/deployment, concurrency
└── roadmap.md         # Tier 3: milestones + open questions (mark as "current intent, may be stale")
```

## Source → destination map (fill in exact headings from the current architecture.md)

- What we're building + OCP principle → `architecture.md` (keep, this is the spine)
- OCP seam table + lifecycle seam register + embeddability register → `seams.md`
- All `## Core interfaces` subsections → `interfaces.md` (verbatim)
- Wire protocol for external transformers → `interfaces.md` (verbatim)
- `project.yml` schema + Persistence & storage layout (DB, filesystem, chokepoints) → `config.md`
- Run pipeline + lifecycle + triggers/deployment + packaging/Docker + concurrency → `runtime.md`
- Repo layout + entrypoints → `runtime.md` (or `architecture.md` overview — choose one, note it)
- Data sensitivity → `config.md`
- Language decision → already an ADR (0001); leave a one-line pointer in `architecture.md`
- Non-goals → `seams.md` (they pair with the "recognized, not built" register)
- Testing seams → `runtime.md`
- Milestones + open questions → `roadmap.md`

## Also create

- `docs/README.md` — the map: one line per doc saying when to read it.

## Verify, then retire

1. Grep the new tree: no remaining `§` references; every original heading present
   somewhere.
2. Update `CLAUDE.md`'s "Where to read" router to point at the new files.
3. Delete this `MIGRATION.md`.
