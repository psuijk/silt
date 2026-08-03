package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// startedEvent and finishedEvent are the two SSE payloads. Each carries exactly
// its own fields — "started" has no report; "finished" always has one — so there
// is no discriminator field and no optional report. The SSE event name
// ("started"/"finished") tells the client which is which.
type startedEvent struct {
	Project string `json:"project"`
	RunID   string `json:"runId"`
	Source  string `json:"source"`
}

type finishedEvent struct {
	Project string           `json:"project"`
	RunID   string           `json:"runId"`
	Source  string           `json:"source"`
	Report  api.SourceReport `json:"report"`
}

// runFinishedEvent is the run-level "done" payload (no source) — the UI's idle signal.
type runFinishedEvent struct {
	Project string `json:"project"`
	RunID   string `json:"runId"`
}

// payloadFor maps an internal event to its SSE event name and JSON payload.
func payloadFor(ev event) (name string, payload any) {
	switch ev.Kind {
	case kindRunFinished:
		return "run-finished", runFinishedEvent{Project: ev.ProjectID, RunID: ev.RunID}
	case kindFinished:
		return "finished", finishedEvent{Project: ev.ProjectID, RunID: ev.RunID, Source: ev.SourceKey, Report: ev.Report}
	default:
		return "started", startedEvent{Project: ev.ProjectID, RunID: ev.RunID, Source: ev.SourceKey}
	}
}

// handleEvents is the SSE stream (§9): the client subscribes once and receives
// progress for every run as named events (started/finished). It streams the whole
// firehose; a client narrows via the optional ?project= filter (applied here,
// above the hub) or client-side by runId. The subscription lives for the
// connection and is dropped when the client disconnects (r.Context() cancels).
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "events: streaming unsupported", http.StatusInternalServerError)
		return
	}
	project := r.URL.Query().Get("project") // optional narrowing, above the hub

	sub := s.hub.subscribe()
	defer sub.unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	fmt.Fprint(w, ": open\n\n") // confirms the stream (and the subscription) is live
	flusher.Flush()

	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done(): // client disconnected
			return
		case ev := <-sub.c:
			if project != "" && ev.ProjectID != project {
				continue
			}
			name, payload := payloadFor(ev)
			b, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
			flusher.Flush()
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n") // keep idle connections alive through proxies
			flusher.Flush()
		}
	}
}
