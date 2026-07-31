// Package server hosts silt's serve-layer adapters — the Connect API, the MCP
// server, and the webhook/worker path (§9). The hub is its first primitive: an
// in-process pub/sub that multiplexes progress from many concurrent runs onto
// streams the serve layer can hand to clients (SSE, §9).
package server

import (
	"sync"

	"github.com/psuijk/silt/internal/api"
)

// eventKind discriminates the two progress signals a run emits, mirroring the
// api.ProgressSink methods (SourceStarted / SourceFinished, see progress.go).
type eventKind int

const (
	kindStarted     eventKind = iota // a source's unit of work is about to run
	kindFinished                     // that source finished (counts + errors in Report)
	kindRunFinished                  // the whole run completed (all sources done) — UI idle signal
)

// event is one progress signal, carrying the run identity the engine lacks. The
// engine emits an anonymous SourceStarted/SourceFinished; the sink stamps
// ProjectID+RunID on the way in (see sinkFor), so a single client stream can tell
// one project's source row from another's. Report is the zero value unless
// Kind == kindFinished.
type event struct {
	ProjectID string
	RunID     string
	Kind      eventKind
	SourceKey string           // always set — which source row this is about
	Report    api.SourceReport // populated only on kindFinished
}

// subBuffer is the per-subscriber channel depth. A burst deeper than this on a
// consumer that isn't draining fast enough is dropped by publish, never queued
// unboundedly and never allowed to block a run (see publish).
const subBuffer = 64

// hub is a dumb broadcast bus: every published event is copied to every current
// subscriber, with no filtering or run-identity awareness of its own. Narrowing
// a client to the run(s) it cares about is done above the hub (in the SSE handler
// or the browser), which keeps the hub trivial and lets a filter be pushed down
// later as a transparent optimization if load ever warrants it.
//
// hub is safe for concurrent use: many runs publish while clients subscribe and
// unsubscribe. publish never blocks on a slow consumer — the live stream is a
// hint, reconciled by clients against the authoritative RunReport, so a dropped
// event is recoverable.
type hub struct {
	mu   sync.Mutex
	subs map[int]chan event
	next int
}

// newHub returns an empty hub ready for subscribers.
func newHub() *hub {
	return &hub{subs: make(map[int]chan event)}
}

// subscribe registers a new consumer and returns its subscription. The caller
// MUST unsubscribe when done (e.g. when an SSE connection drops) or the channel
// leaks. Each subscriber gets its own buffered channel so one slow consumer drops
// only its own events, isolating it from runs and other subscribers.
func (h *hub) subscribe() *subscription {
	ch := make(chan event, subBuffer)
	h.mu.Lock()
	id := h.next
	h.next++
	h.subs[id] = ch
	h.mu.Unlock()
	return &subscription{c: ch, hub: h, id: id}
}

// publish copies ev to every current subscriber. The send is non-blocking: if a
// subscriber's buffer is full the event is dropped for that subscriber, so a slow
// consumer can never stall a run (the api.ProgressSink "MUST NOT block" contract)
// or any other subscriber.
func (h *hub) publish(ev event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default: // buffer full — drop for this subscriber, never block
		}
	}
}

// subscription is one consumer's handle on the hub. Receive events from c; call
// unsubscribe exactly when finished (unsubscribe is idempotent).
type subscription struct {
	c   <-chan event
	hub *hub
	id  int
}

// unsubscribe removes the subscription and closes its channel. It is safe to call
// more than once. Because publish and unsubscribe both hold the hub lock, publish
// never sends on a channel unsubscribe has already closed.
func (s *subscription) unsubscribe() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if ch, ok := s.hub.subs[s.id]; ok {
		delete(s.hub.subs, s.id)
		close(ch)
	}
}
