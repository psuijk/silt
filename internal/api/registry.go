package api

import "sync"

// Registry is a concurrency-safe, string-keyed set of one seam implementation
// type — e.g. Registry[Connector], Registry[Transformer], Registry[ManifestWriter].
// Impls register themselves at init(); the engine receives the populated
// registries by construction (§4.6). Adding a built-in = a new file + init(); core
// never changes.
type Registry[T any] struct {
	mu    sync.RWMutex
	items map[string]T
}

// NewRegistry returns an empty registry.
func NewRegistry[T any]() *Registry[T] {
	return &Registry[T]{items: make(map[string]T)}
}

// Register adds v under key. It panics on a duplicate key: registration happens at
// init(), so a collision is a wiring bug that should surface at startup, loudly.
func (r *Registry[T]) Register(key string, v T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.items[key]; dup {
		panic("api: duplicate registry key " + key)
	}
	r.items[key] = v
}

// Get returns the impl registered under key, and whether one was found.
func (r *Registry[T]) Get(key string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.items[key]
	return v, ok
}
