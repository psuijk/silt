package api

// ProgressSink observes a Run as it walks its sources, so a caller can surface
// live progress (the UI shows each source in-progress/succeeded while the run is
// going, §9). The Engine fires SourceStarted then SourceFinished per source; the
// RunReport is still the terminal summary. This is the ONLY progress seam — the
// engine knows nothing about transport (SSE/WebSocket) or run identity.
//
// Run identity (which project/run an event belongs to) is bound by the CALLER,
// not passed on each call: the serve adapter constructs a sink that already knows
// its (project, runID) and stamps them as it forwards to a hub. That keeps the
// engine dumb and lets one browser connection multiplex many concurrent runs
// ("update all") with no engine change.
//
// Implementations MUST NOT block the run — a slow consumer buffers/drops on its
// own side; the engine's throughput does not depend on consumer speed.
type ProgressSink interface {
	SourceStarted(key string)       // a source's unit of work is about to run
	SourceFinished(sr SourceReport) // that source finished (its counts + errors)
}

// NopSink is the do-nothing sink for callers that don't want live progress (tests,
// scheduled runs). Run behaves exactly as if no sink were involved.
type NopSink struct{}

func (NopSink) SourceStarted(string)        {}
func (NopSink) SourceFinished(SourceReport) {}
