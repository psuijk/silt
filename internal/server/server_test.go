package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// fakeEngine records the projects it's asked to run; it can emit progress via
// onRun and block on release so tests can observe concurrency.
type fakeEngine struct {
	mu      sync.Mutex
	calls   []string
	entered chan string                 // receives project id when Run is entered (optional)
	release chan struct{}               // Run returns once this is closed (optional)
	onRun   func(sink api.ProgressSink) // optional progress emission
}

func (e *fakeEngine) Run(_ context.Context, project string, _ []string, _ bool, sink api.ProgressSink) (api.RunReport, error) {
	e.mu.Lock()
	e.calls = append(e.calls, project)
	e.mu.Unlock()
	if e.entered != nil {
		e.entered <- project
	}
	if e.onRun != nil {
		e.onRun(sink)
	}
	if e.release != nil {
		<-e.release
	}
	return api.RunReport{ProjectID: project}, nil
}

func (e *fakeEngine) projectCalls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

type fakeProjects struct{ ids []string }

func (f fakeProjects) ListProjects() ([]api.Project, error) {
	ps := make([]api.Project, len(f.ids))
	for i, id := range f.ids {
		ps[i] = api.Project{ID: id}
	}
	return ps, nil
}

// --- orchestration ---------------------------------------------------------

// trigger mints a runID and runs the engine with a sink stamped for (project,
// runID); a hub subscriber must see progress carrying exactly that identity.
func TestTriggerStampsRunIDOntoProgress(t *testing.T) {
	e := &fakeEngine{onRun: func(sink api.ProgressSink) { sink.SourceStarted("transcripts") }}
	s := New(context.Background(), e, fakeProjects{})
	sub := s.hub.subscribe()
	defer sub.unsubscribe()

	runID := s.trigger("projA")
	s.Wait()

	select {
	case ev := <-sub.c:
		if ev.ProjectID != "projA" || ev.RunID != runID {
			t.Fatalf("event %+v; want project projA, runID %s", ev, runID)
		}
	default:
		t.Fatal("no progress event published")
	}
}

// update-all triggers one run per registered project, with distinct runIDs.
func TestUpdateAllTriggersEachProject(t *testing.T) {
	e := &fakeEngine{}
	s := New(context.Background(), e, fakeProjects{ids: []string{"a", "b", "c"}})

	ids, err := s.updateAll()
	if err != nil {
		t.Fatal(err)
	}
	s.Wait()

	if len(ids) != 3 || ids[0] == ids[1] || ids[1] == ids[2] || ids[0] == ids[2] {
		t.Fatalf("want 3 distinct runIDs, got %v", ids)
	}
	got := map[string]bool{}
	for _, c := range e.projectCalls() {
		got[c] = true
	}
	for _, want := range []string{"a", "b", "c"} {
		if !got[want] {
			t.Fatalf("project %q was not run; calls=%v", want, e.projectCalls())
		}
	}
}

// Two triggered runs must be in flight simultaneously — proving goroutine-per-run,
// not serial execution.
func TestRunsExecuteConcurrently(t *testing.T) {
	entered := make(chan string, 2)
	release := make(chan struct{})
	e := &fakeEngine{entered: entered, release: release}
	s := New(context.Background(), e, fakeProjects{})

	s.trigger("a")
	s.trigger("b")

	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case p := <-entered:
			got[p] = true
		case <-time.After(time.Second):
			t.Fatal("both runs did not start concurrently")
		}
	}
	if !got["a"] || !got["b"] {
		t.Fatalf("expected both runs in flight, got %v", got)
	}
	close(release)
	s.Wait()
}

// --- HTTP ------------------------------------------------------------------

func TestHandleTriggerReturnsRunID(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{})

	req := httptest.NewRequest(http.MethodPost, "/trigger", strings.NewReader(`{"project":"p1"}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	s.Wait()

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var resp struct {
		RunID string `json:"runId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RunID == "" {
		t.Fatal("no runId in response")
	}
}

func TestHandleTriggerRejectsEmptyBody(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{})

	req := httptest.NewRequest(http.MethodPost, "/trigger", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400 for missing project", rec.Code)
	}
}

func TestHandleUpdateAllReturnsRunIDs(t *testing.T) {
	e := &fakeEngine{}
	s := New(context.Background(), e, fakeProjects{ids: []string{"a", "b"}})

	req := httptest.NewRequest(http.MethodPost, "/update-all", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	s.Wait()

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var resp struct {
		RunIDs []string `json:"runIds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.RunIDs) != 2 {
		t.Fatalf("got %d runIds, want 2", len(resp.RunIDs))
	}
}
