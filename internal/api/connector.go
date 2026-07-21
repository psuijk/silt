package api

import (
	"context"
	"time"

	"gopkg.in/yaml.v3"
)

// Connector knows a source AND how to tell what's new from it. It does not know
// output format (Transformer's job) or filesystem layout (the resolver's job).
// Detection lives inside Pull — there is no separate strategy object (§4.1, 0003).
type Connector interface {
	// Type is the connector's registry key ("readai", "gdoc", "local", ...).
	Type() string

	// ParseConfig decodes + validates THIS connector's `config:` block into its own
	// typed params. The engine attaches the result to SourceConfig.FetchParams; Pull
	// reads it back off cfg. Connector-specific schema stays here, not in core.
	ParseConfig(raw yaml.Node) (any, error)

	// Pull compares the source against what's already indexed for THIS source (via
	// existing) and returns only new/changed content. A date-based source may
	// return many, a single-doc source 0 or 1. Token-based sources read/write the
	// opaque cursor; others ignore it. Returning an error fails only this source —
	// the run continues (§8.1).
	Pull(ctx context.Context, cfg SourceConfig, existing Existing, cursor Cursor) ([]RawContent, error)
}

// Existing is a read-only view the engine hands a connector over its OWN
// already-indexed artifacts, scoped by source_key, so the connector can decide
// what's new without the engine knowing the detection method (§3, §4.3).
type Existing interface {
	// Latest reports the semantic timestamp (OccurredAt, else FetchedAt) of the
	// newest indexed artifact for this source; ok is false if there are none.
	// Date-based connectors query their API for anything newer.
	Latest() (t time.Time, ok bool)
	// HasHash reports whether an artifact with this source (pre-transform) hash is
	// already indexed — the content-hash detection check (0007).
	HasHash(hash string) bool
	// Has reports whether any revision of this source item id is already indexed.
	Has(sourceID string) bool
}

// Cursor is one opaque, engine-persisted string. Only connectors whose "what's
// new" cannot be derived from Existing use it (change-token sources like Google
// Docs). The engine saves it only after the source's items are written, and only
// if it Changed (§4.3, §8.1).
type Cursor interface {
	Get() string      // current token ("" if none yet)
	Set(token string) // stage a new token
	Changed() bool    // did Set change the value this run?
}
