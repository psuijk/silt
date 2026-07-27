package core

import (
	"context"
	"sync"
)

// Limiter bounds how many operations run concurrently PER key, where the key is a
// source type (the §8.2 "shared API rate budget"). All work against one external
// API — every readai Pull across every project and every concurrent run — shares
// one budget, so firing many runs at once cannot exceed an API's rate limit:
// excess Acquire calls block until a slot frees. It is process-global (one
// Limiter, injected into the Engine) and acquired around conn.Pull.
type Limiter struct {
	mu     sync.Mutex
	sems   map[string]chan struct{} // per-key semaphore, lazily created
	limits map[string]int           // explicit per-key caps
	def    int                      // cap for keys not in limits
}

// NewLimiter builds a limiter from explicit per-type caps plus a default for any
// type not listed. Every cap is clamped to >= 1: "unlimited" is deliberately
// unavailable, because an unconfigured type must never mean "fire everything" —
// that is exactly what bans you. limits may be nil.
func NewLimiter(limits map[string]int, def int) *Limiter {
	if def < 1 {
		def = 1
	}
	return &Limiter{
		sems:   make(map[string]chan struct{}),
		limits: limits,
		def:    def,
	}
}

// Acquire blocks until a concurrency slot for key is free, then returns a release
// func the caller MUST call once to free the slot — typically deferred right
// after Acquire. If ctx is cancelled while waiting, Acquire returns ctx.Err() and
// a no-op release (nothing was acquired). release is idempotent.
func (l *Limiter) Acquire(ctx context.Context, key string) (func(), error) {
	sem := l.semFor(key)
	select {
	case sem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-sem }) }, nil
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}

// semFor returns key's semaphore, creating it on first use sized to key's cap.
func (l *Limiter) semFor(key string) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	sem, ok := l.sems[key]
	if !ok {
		size := l.def
		if n, set := l.limits[key]; set {
			if n < 1 {
				n = 1
			}
			size = n
		}
		sem = make(chan struct{}, size)
		l.sems[key] = sem
	}
	return sem
}
