package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

type sseFrame struct{ event, data string }

// sseFrames parses the stream into (event name, data payload) pairs.
func sseFrames(sc *bufio.Scanner) <-chan sseFrame {
	out := make(chan sseFrame, 8)
	go func() {
		var name string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				out <- sseFrame{name, strings.TrimPrefix(line, "data: ")}
				name = ""
			}
		}
	}()
	return out
}

func recvFrame(t *testing.T, frames <-chan sseFrame) sseFrame {
	t.Helper()
	select {
	case f := <-frames:
		return f
	case <-time.After(2 * time.Second):
		t.Fatal("no SSE frame received")
		return sseFrame{}
	}
}

// A subscriber on /events receives started/finished as named SSE events, each
// with its own payload shape (finished carries the report; started does not).
func TestEventsStreamsNamedEvents(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// http.Get returns once headers are received — which the handler flushes only
	// after subscribing — so the subscription is live before we publish.
	resp, err := http.Get(ts.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := sseFrames(bufio.NewScanner(resp.Body))

	s.hub.publish(event{ProjectID: "projA", RunID: "r1", Kind: kindStarted, SourceKey: "transcripts"})
	f := recvFrame(t, frames)
	if f.event != "started" {
		t.Fatalf("event name %q, want started", f.event)
	}
	var st startedEvent
	if err := json.Unmarshal([]byte(f.data), &st); err != nil {
		t.Fatalf("bad started json %q: %v", f.data, err)
	}
	if st.Project != "projA" || st.RunID != "r1" || st.Source != "transcripts" {
		t.Fatalf("unexpected started payload: %+v", st)
	}

	s.hub.publish(event{ProjectID: "projA", RunID: "r1", Kind: kindFinished, SourceKey: "transcripts",
		Report: api.SourceReport{Key: "transcripts", Pulled: 3, Written: 3}})
	f = recvFrame(t, frames)
	if f.event != "finished" {
		t.Fatalf("event name %q, want finished", f.event)
	}
	var fin finishedEvent
	if err := json.Unmarshal([]byte(f.data), &fin); err != nil {
		t.Fatalf("bad finished json %q: %v", f.data, err)
	}
	if fin.Report.Pulled != 3 || fin.Report.Written != 3 {
		t.Fatalf("finished report not carried: %+v", fin.Report)
	}
}

// ?project= narrows the stream: events for other projects are dropped above the hub.
func TestEventsFilterByProject(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/events?project=projA")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := sseFrames(bufio.NewScanner(resp.Body))

	s.hub.publish(event{ProjectID: "projB", RunID: "rB", Kind: kindStarted, SourceKey: "x"}) // filtered out
	s.hub.publish(event{ProjectID: "projA", RunID: "rA", Kind: kindStarted, SourceKey: "y"}) // passes

	f := recvFrame(t, frames)
	var st startedEvent
	if err := json.Unmarshal([]byte(f.data), &st); err != nil {
		t.Fatalf("bad json %q: %v", f.data, err)
	}
	if st.Project != "projA" {
		t.Fatalf("expected only projA through the filter, got %+v", st)
	}
}
