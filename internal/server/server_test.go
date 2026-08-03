package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	mu         sync.Mutex
	calls      []string
	entered    chan string                 // receives project id when Run is entered (optional)
	release    chan struct{}               // Run returns once this is closed (optional)
	onRun      func(sink api.ProgressSink) // optional progress emission
	payloadErr error                       // if set, Payload returns it
}

// Payload echoes the project id (or the configured error) so the handler test can
// assert the id came off the path and the body/headers are wired.
func (e *fakeEngine) Payload(project string) (string, error) {
	if e.payloadErr != nil {
		return "", e.payloadErr
	}
	return "PAYLOAD:" + project, nil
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

type fakeProjects struct {
	ids       []string
	sources   []api.SourceConfig // returned by LoadConfig (for the project-detail handler)
	artifacts []api.ArtifactRef  // returned by ArtifactsForWindow (for the artifacts handler)
	lastRun   time.Time          // returned by LastRun
	lastRunOK bool
}

func (f fakeProjects) ListProjects() ([]api.Project, error) {
	ps := make([]api.Project, len(f.ids))
	for i, id := range f.ids {
		ps[i] = api.Project{ID: id, VaultPath: "/vault/" + id}
	}
	return ps, nil
}

func (f fakeProjects) LoadConfig(project string) (api.ProjectConfig, error) {
	return api.ProjectConfig{ID: project, Raw: api.FolderConfig{Sources: f.sources}}, nil
}

func (f fakeProjects) Project(id string) (api.Project, error) {
	for _, x := range f.ids {
		if x == id {
			return api.Project{ID: id, VaultPath: "/vault/" + id}, nil
		}
	}
	return api.Project{}, fmt.Errorf("not registered: %s", id)
}

func (f fakeProjects) RegisterProject(api.Project) error { return nil }

func (f fakeProjects) ArtifactsForWindow(string, api.Window) ([]api.ArtifactRef, error) {
	return f.artifacts, nil
}

func (f fakeProjects) LastRun(string) (time.Time, bool, error) {
	return f.lastRun, f.lastRunOK, nil
}

func (f fakeProjects) SaveConfig(string, api.ProjectConfig) error { return nil }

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

// POST /update/{project} runs exactly that project (id read from the path) and
// returns its runID.
func TestHandleUpdateOneReturnsRunID(t *testing.T) {
	e := &fakeEngine{}
	s := New(context.Background(), e, fakeProjects{})

	req := httptest.NewRequest(http.MethodPost, "/update/p1", nil)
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
	if calls := e.projectCalls(); len(calls) != 1 || calls[0] != "p1" {
		t.Fatalf("engine calls %v; want [p1] (project must come from the path)", calls)
	}
}

// POST /update with no id runs every registered project.
func TestHandleUpdateAllReturnsRunIDs(t *testing.T) {
	e := &fakeEngine{}
	s := New(context.Background(), e, fakeProjects{ids: []string{"a", "b"}})

	req := httptest.NewRequest(http.MethodPost, "/update", nil)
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

// GET /payload/{project} returns the composed manifest as text/markdown, with the
// project id taken from the path.
func TestHandlePayloadReturnsManifest(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{})

	req := httptest.NewRequest(http.MethodGet, "/payload/axiom", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); body != "PAYLOAD:axiom" {
		t.Fatalf("body = %q, want PAYLOAD:axiom (project from path)", body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Fatalf("content-type = %q, want text/markdown; charset=utf-8", ct)
	}
}

// A compose error surfaces as 500 (not a panic or empty 200).
func TestHandlePayloadErrorIs500(t *testing.T) {
	s := New(context.Background(), &fakeEngine{payloadErr: errors.New("boom")}, fakeProjects{})

	req := httptest.NewRequest(http.MethodGet, "/payload/axiom", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}

// GET /projects returns the registry as a JSON array of {id, vaultPath}.
func TestHandleListProjects(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"a", "b"}})

	req := httptest.NewRequest(http.MethodGet, "/projects", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var got []struct {
		ID        string `json:"id"`
		VaultPath string `json:"vaultPath"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" || got[0].VaultPath != "/vault/a" {
		t.Fatalf("projects = %+v; want a,b with vault paths", got)
	}
}

// POST /projects registers a new project from {id, vaultPath} — the UI's "New project".
func TestHandleCreateProject(t *testing.T) {
	vault := t.TempDir() // must be an existing directory
	s := New(context.Background(), &fakeEngine{}, fakeProjects{})

	body := fmt.Sprintf(`{"id":"newproj","vaultPath":%q}`, vault)
	req := httptest.NewRequest(http.MethodPost, "/projects", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
}

// A duplicate id (already registered) is a 409, not a 500 or a silent overwrite.
func TestHandleCreateProjectDuplicateIs409(t *testing.T) {
	vault := t.TempDir()
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"taken"}})

	body := fmt.Sprintf(`{"id":"taken","vaultPath":%q}`, vault)
	req := httptest.NewRequest(http.MethodPost, "/projects", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}
}

// A vault path that isn't an existing directory is a 400 (caught before registration).
func TestHandleCreateProjectBadVaultIs400(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{})

	req := httptest.NewRequest(http.MethodPost, "/projects", strings.NewReader(`{"id":"p","vaultPath":"/no/such/dir/xyzzy"}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// GET /projects/{project} returns the project id + its flattened sources.
func TestHandleGetProject(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{sources: []api.SourceConfig{
		{Key: "axiom-calls", Type: "readai", Dest: "transcripts"},
	}})

	req := httptest.NewRequest(http.MethodGet, "/projects/axiom", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var got struct {
		ID      string `json:"id"`
		Sources []struct {
			Key, Type, Dest string
		} `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "axiom" || len(got.Sources) != 1 || got.Sources[0].Key != "axiom-calls" || got.Sources[0].Type != "readai" {
		t.Fatalf("project detail = %+v; want axiom with source axiom-calls/readai", got)
	}
}

// GET /projects/{project}/artifacts returns indexed docs with vault-relative paths.
func TestHandleGetArtifacts(t *testing.T) {
	occ := time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"axiom"}, artifacts: []api.ArtifactRef{
		{SourceKey: "axiom-calls", SourceType: "readai", Path: "/vault/axiom/raw/transcripts/2026-07/m1.txt", Title: "Sync", OccurredAt: &occ},
	}})

	req := httptest.NewRequest(http.MethodGet, "/projects/axiom/artifacts", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var got []struct{ Path, Title, Type, Date string }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "raw/transcripts/2026-07/m1.txt" || got[0].Type != "readai" || got[0].Date != "2026-07-17" {
		t.Fatalf("artifacts = %+v; want vault-relative readai doc dated 2026-07-17", got)
	}
}
