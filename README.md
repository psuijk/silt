# silt

Silt is an optional automation layer that keeps a vault's `raw/` fresh from remote
sources (meeting transcripts, tickets, docs) and hands a downstream agent a
**self-describing manifest** of what changed — so the agent knows exactly what to
(re)ingest into the vault's `wiki/`. Silt organizes and tracks the documents that
feed context; it does not store context itself.

A **vault** is silt-agnostic (`CLAUDE.md` + `raw/` + `wiki/`); **silt** is a
standalone app — a server with a CLI and a local UI — that you point at vaults. The
manifest carries its own read instructions, so there's nothing to paste into the
consuming agent.

- Architecture and design → `docs/architecture.md`
- Design decisions (and deliberate non-decisions) → `docs/decisions/`
- Agent-facing invariants → `docs/CLAUDE.md`
