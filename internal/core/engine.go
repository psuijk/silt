package core

import "github.com/psuijk/silt/internal/api"

// Engine owns silt's orchestration (§8.1). Every seam it drives is injected by
// construction — the same Engine serves CLI, cron, and webhook worker; only the
// (project, sources) scope of a Run differs. It holds no per-run state.
type Engine struct {
	store        api.Store
	blobs        api.Blobs
	connectors   *api.Registry[api.Connector]
	transformers *api.Registry[api.Transformer]
	resolver     PathResolver
}

// NewEngine wires the engine's dependencies. The registries are the populated
// connector/transformer sets (impls register at init(), §4.6); the resolver is
// pure and stateless (§6.2).
func NewEngine(
	store api.Store,
	blobs api.Blobs,
	connectors *api.Registry[api.Connector],
	transformers *api.Registry[api.Transformer],
) *Engine {
	return &Engine{
		store:        store,
		blobs:        blobs,
		connectors:   connectors,
		transformers: transformers,
	}
}
