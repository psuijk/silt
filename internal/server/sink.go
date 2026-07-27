package server

import "github.com/psuijk/silt/internal/api"

// sinkFor returns an api.ProgressSink bound to one run. It is the producer-side
// adapter: the engine emits anonymous SourceStarted/SourceFinished calls, and the
// returned sink stamps each with (projectID, runID) before publishing to the hub.
// This is the only thing the engine sees — it stays ignorant of the hub, of
// event, and of run identity (the transport-adapter seam, §1 OCP; progress.go).
//
// runSink implements the existing api.ProgressSink contract; it deliberately has
// no interface of its own, since a one-implementation interface would be needless
// indirection.
func (h *hub) sinkFor(projectID, runID string) api.ProgressSink {
	return runSink{projectID: projectID, runID: runID, hub: h}
}

// runSink is a stateless per-run stamper. It holds no pub/sub machinery of its
// own — it only translates the two ProgressSink calls into events and forwards
// them to the hub's shared publish.
type runSink struct {
	projectID string
	runID     string
	hub       *hub
}

func (s runSink) SourceStarted(key string) {
	s.hub.publish(event{ProjectID: s.projectID, RunID: s.runID, Kind: kindStarted, SourceKey: key})
}

func (s runSink) SourceFinished(sr api.SourceReport) {
	s.hub.publish(event{ProjectID: s.projectID, RunID: s.runID, Kind: kindFinished, SourceKey: sr.Key, Report: sr})
}
