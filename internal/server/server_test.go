package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

	pendingStatus api.PendingStatus // returned by PendingStatus
	pendingText   string            // returned by PendingPayload (text)
	pendingMark   api.Seq           // returned by PendingPayload (mark)
	pendingErr    error             // if set, PendingStatus/PendingPayload return it

	ackedProject string  // last Ack project
	ackedMark    api.Seq // last Ack mark
}

func (e *fakeEngine) PendingStatus(string) (api.PendingStatus, error) {
	return e.pendingStatus, e.pendingErr
}

func (e *fakeEngine) PendingPayload(string) (string, api.Seq, error) {
	return e.pendingText, e.pendingMark, e.pendingErr
}

func (e *fakeEngine) Ack(project string, mark api.Seq) error {
	e.ackedProject, e.ackedMark = project, mark
	return nil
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
	ids           []string
	sources       []api.SourceConfig // returned by LoadConfig (for the project-detail handler)
	artifacts     []api.ArtifactRef  // returned by ArtifactsForWindow (for the artifacts handler)
	lastRun       time.Time          // returned by LastRun
	lastRunOK     bool
	lastRunReport api.RunReport // returned by LastRunReport
	lastReportOK  bool
	vaultOverride string // if set, Project returns this as VaultPath (real dir for silt.md tests)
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
			vp := "/vault/" + id
			if f.vaultOverride != "" {
				vp = f.vaultOverride
			}
			return api.Project{ID: id, VaultPath: vp}, nil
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

func (f fakeProjects) LastRunReport(string) (api.RunReport, bool, error) {
	return f.lastRunReport, f.lastReportOK, nil
}

func (f fakeProjects) SaveConfig(string, api.ProjectConfig) error { return nil }
func (f fakeProjects) DeleteProject(string) error                 { return nil }
func (f fakeProjects) DeleteSourceData(string, string) error      { return nil }

// fakeConns is a stand-in connection manager: List returns canned state, Begin records
// calls and returns a canned consent URL (or fails if beginErr is set).
type fakeConns struct {
	list         []api.Connection
	beginErr     error
	begun        []string
	disconnected []string
}

func (f *fakeConns) List() []api.Connection { return f.list }
func (f *fakeConns) Begin(provider string) (string, error) {
	if f.beginErr != nil {
		return "", f.beginErr
	}
	f.begun = append(f.begun, provider)
	return "https://auth.example/consent?x=1", nil
}
func (f *fakeConns) Disconnect(provider string) error {
	f.disconnected = append(f.disconnected, provider)
	return nil
}

// --- orchestration ---------------------------------------------------------

// A run self-heals a missing silt.md, so a vault created before the marker existed gets
// wired on its next update without a manual step.
func TestTriggerSelfHealsSiltMarker(t *testing.T) {
	vault := t.TempDir() // real dir, no silt.md yet
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"p"}, vaultOverride: vault}, &fakeConns{})

	s.trigger("p")
	s.Wait()

	marker, err := os.ReadFile(filepath.Join(vault, "silt.md"))
	if err != nil {
		t.Fatalf("silt.md not self-healed: %v", err)
	}
	if !strings.Contains(string(marker), "p") {
		t.Fatalf("silt.md missing project id; got:\n%s", marker)
	}
}

// Self-heal is create-if-missing: an existing silt.md (which a user may have edited) is
// left untouched, not overwritten on every run.
func TestTriggerKeepsExistingSiltMarker(t *testing.T) {
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, "silt.md"), []byte("USER EDITED"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"p"}, vaultOverride: vault}, &fakeConns{})

	s.trigger("p")
	s.Wait()

	b, _ := os.ReadFile(filepath.Join(vault, "silt.md"))
	if string(b) != "USER EDITED" {
		t.Fatalf("self-heal clobbered an existing marker: %q", b)
	}
}

// mcpServersIn reads the mcpServers map out of a vault's .mcp.json.
func mcpServersIn(t *testing.T, vault string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vault, ".mcp.json"))
	if err != nil {
		t.Fatalf("read .mcp.json: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatalf(".mcp.json isn't valid JSON: %v", err)
	}
	servers, _ := root["mcpServers"].(map[string]any)
	return servers
}

// A vault with no .mcp.json gets one created, carrying the silt server.
func TestMergeMCPConfigCreates(t *testing.T) {
	vault := t.TempDir()
	outcome, err := mergeMCPConfig(vault)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "created" {
		t.Fatalf("outcome = %q, want created", outcome)
	}
	if _, ok := mcpServersIn(t, vault)["silt"]; !ok {
		t.Fatalf("silt server not added")
	}
}

// The merge is non-destructive: other servers in an existing .mcp.json survive.
func TestMergeMCPConfigPreservesOtherServers(t *testing.T) {
	vault := t.TempDir()
	if err := os.WriteFile(filepath.Join(vault, ".mcp.json"),
		[]byte(`{"mcpServers":{"github":{"command":"gh-mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	outcome, err := mergeMCPConfig(vault)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != "merged" {
		t.Fatalf("outcome = %q, want merged", outcome)
	}
	servers := mcpServersIn(t, vault)
	if _, ok := servers["github"]; !ok {
		t.Fatalf("github server was clobbered: %v", servers)
	}
	silt, _ := servers["silt"].(map[string]any)
	if silt["url"] != mcpEndpointURL {
		t.Fatalf("silt url = %v, want %q", silt["url"], mcpEndpointURL)
	}
}

// An existing but unparseable .mcp.json is refused, not mangled.
func TestMergeMCPConfigRefusesUnparseable(t *testing.T) {
	vault := t.TempDir()
	bad := []byte("{ not json")
	if err := os.WriteFile(filepath.Join(vault, ".mcp.json"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mergeMCPConfig(vault); err == nil {
		t.Fatal("want an error for unparseable .mcp.json")
	}
	if b, _ := os.ReadFile(filepath.Join(vault, ".mcp.json")); string(b) != string(bad) {
		t.Fatalf("unparseable .mcp.json was modified: %q", b)
	}
}

// POST /projects/{project}/mcp-config wires the vault and reports the outcome.
func TestHandleWireMCP(t *testing.T) {
	vault := t.TempDir()
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"p"}, vaultOverride: vault}, &fakeConns{})

	req := httptest.NewRequest(http.MethodPost, "/projects/p/mcp-config", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := mcpServersIn(t, vault)["silt"]; !ok {
		t.Fatalf("silt server not written to vault .mcp.json")
	}
}

// trigger mints a runID and runs the engine with a sink stamped for (project,
// runID); a hub subscriber must see progress carrying exactly that identity.
func TestTriggerStampsRunIDOntoProgress(t *testing.T) {
	e := &fakeEngine{onRun: func(sink api.ProgressSink) { sink.SourceStarted("transcripts") }}
	s := New(context.Background(), e, fakeProjects{}, &fakeConns{})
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
	s := New(context.Background(), e, fakeProjects{ids: []string{"a", "b", "c"}}, &fakeConns{})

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
	s := New(context.Background(), e, fakeProjects{}, &fakeConns{})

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
	s := New(context.Background(), e, fakeProjects{}, &fakeConns{})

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
	s := New(context.Background(), e, fakeProjects{ids: []string{"a", "b"}}, &fakeConns{})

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
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})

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
	s := New(context.Background(), &fakeEngine{payloadErr: errors.New("boom")}, fakeProjects{}, &fakeConns{})

	req := httptest.NewRequest(http.MethodGet, "/payload/axiom", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}

// GET /projects returns the registry as a JSON array of {id, vaultPath}.
func TestHandleListProjects(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"a", "b"}}, &fakeConns{})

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
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})

	body := fmt.Sprintf(`{"id":"newproj","vaultPath":%q}`, vault)
	req := httptest.NewRequest(http.MethodPost, "/projects", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	// Creating a project drops a silt.md at the vault root carrying the project id, so an
	// agent working in the vault can learn which project to name in silt_* calls.
	marker, err := os.ReadFile(filepath.Join(vault, "silt.md"))
	if err != nil {
		t.Fatalf("silt.md not written: %v", err)
	}
	if !strings.Contains(string(marker), "newproj") {
		t.Fatalf("silt.md missing project id; got:\n%s", marker)
	}
}

// A duplicate id (already registered) is a 409, not a 500 or a silent overwrite.
func TestHandleCreateProjectDuplicateIs409(t *testing.T) {
	vault := t.TempDir()
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"taken"}}, &fakeConns{})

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
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})

	req := httptest.NewRequest(http.MethodPost, "/projects", strings.NewReader(`{"id":"p","vaultPath":"/no/such/dir/xyzzy"}`))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// GET /projects/{project}/lastrun returns the last run's per-source outcomes (incl. errors).
func TestHandleLastRun(t *testing.T) {
	rep := api.RunReport{Sources: []api.SourceReport{
		{Key: "spec", Written: 0, Pulled: 0, Failed: 0, Errors: []string{"gdoc: boom"}},
	}}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{lastRunReport: rep, lastReportOK: true}, &fakeConns{})

	req := httptest.NewRequest(http.MethodGet, "/projects/p/lastrun", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var got []struct {
		Source string   `json:"source"`
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Source != "spec" || len(got[0].Errors) != 1 {
		t.Fatalf("lastrun = %+v; want one source 'spec' with an error", got)
	}
}

// A never-run project returns an empty array (not null, not an error).
func TestHandleLastRunNeverRun(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	req := httptest.NewRequest(http.MethodGet, "/projects/p/lastrun", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("status %d body %q; want 200 []", rec.Code, rec.Body.String())
	}
}

// Omitting the key auto-generates one (the UI no longer asks for a key).
func TestHandleAddSourceGeneratesKey(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	body := `{"dest":"transcripts","type":"readai","config":{"folder":"Banks Construction"}}`
	req := httptest.NewRequest(http.MethodPost, "/projects/p/sources", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201 (key auto-generated); body=%s", rec.Code, rec.Body.String())
	}
}

// uniqueSourceKey derives a readable key and de-duplicates it.
func TestUniqueSourceKey(t *testing.T) {
	withBanks := api.ProjectConfig{Raw: api.FolderConfig{Sources: []api.SourceConfig{{Key: "banks-construction"}}}}
	if k := uniqueSourceKey(withBanks, "readai", "transcripts", map[string]string{"folder": "Banks Construction"}); k != "banks-construction-2" {
		t.Fatalf("key = %q, want banks-construction-2 (readai folder, deduped)", k)
	}
	if k := uniqueSourceKey(api.ProjectConfig{}, "gdoc", "References", nil); k != "references" {
		t.Fatalf("key = %q, want references (falls back to dest)", k)
	}
	if k := uniqueSourceKey(api.ProjectConfig{}, "local", "", nil); k != "local" {
		t.Fatalf("key = %q, want local (falls back to type)", k)
	}
}

// Adding a source whose key already exists in the project is a 409.
func TestHandleAddSourceDuplicateKeyIs409(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{sources: []api.SourceConfig{
		{Key: "spec", Type: "gdoc", Dest: "References"},
	}}, &fakeConns{})

	body := `{"key":"spec","dest":"References","type":"gdoc","config":{"doc_id":"x"}}`
	req := httptest.NewRequest(http.MethodPost, "/projects/p/sources", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409 for a duplicate source key", rec.Code)
	}
}

// DELETE /connect/{provider} clears that provider's connection.
func TestHandleDisconnect(t *testing.T) {
	conns := &fakeConns{}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, conns)
	req := httptest.NewRequest(http.MethodDelete, "/connect/gdoc", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rec.Code)
	}
	if len(conns.disconnected) != 1 || conns.disconnected[0] != "gdoc" {
		t.Fatalf("Disconnect calls = %v; want [gdoc]", conns.disconnected)
	}
}

// DELETE /projects/{project} removes the project (204).
func TestHandleDeleteProject(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, &fakeConns{})
	req := httptest.NewRequest(http.MethodDelete, "/projects/p", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", rec.Code)
	}
}

// DELETE /projects/{project}/sources/{key} removes an existing source (204); a missing
// key is a 404.
func TestHandleDeleteSource(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{sources: []api.SourceConfig{
		{Key: "spec", Type: "gdoc", Dest: "refs"},
	}}, &fakeConns{})

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/projects/p/sources/spec", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete existing: status %d, want 204", rec.Code)
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/projects/p/sources/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: status %d, want 404", rec.Code)
	}
}

// GET /connections returns each integration's auth state as JSON.
func TestHandleListConnections(t *testing.T) {
	conns := &fakeConns{list: []api.Connection{{Provider: "gdoc", Connected: true}, {Provider: "readai", Connected: false}}}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, conns)

	req := httptest.NewRequest(http.MethodGet, "/connections", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	var got []struct {
		Provider  string `json:"provider"`
		Connected bool   `json:"connected"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Provider != "gdoc" || !got[0].Connected || got[1].Connected {
		t.Fatalf("connections = %+v; want gdoc connected, readai not", got)
	}
}

// POST /connect/{provider} begins that provider's connect and returns the consent URL.
func TestHandleConnect(t *testing.T) {
	conns := &fakeConns{}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, conns)

	req := httptest.NewRequest(http.MethodPost, "/connect/gdoc", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		AuthorizeURL string `json:"authorizeUrl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AuthorizeURL == "" {
		t.Fatal("response missing authorizeUrl")
	}
	if len(conns.begun) != 1 || conns.begun[0] != "gdoc" {
		t.Fatalf("Begin calls = %v; want [gdoc] (provider from path)", conns.begun)
	}
}

// A failed begin (already connecting, listener bind, etc.) surfaces as 502.
func TestHandleConnectFailureIs502(t *testing.T) {
	conns := &fakeConns{beginErr: errors.New("already connecting")}
	s := New(context.Background(), &fakeEngine{}, fakeProjects{}, conns)

	req := httptest.NewRequest(http.MethodPost, "/connect/gdoc", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", rec.Code)
	}
}

// GET /projects/{project} returns the project id + its flattened sources.
func TestHandleGetProject(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{sources: []api.SourceConfig{
		{Key: "axiom-calls", Type: "readai", Dest: "transcripts"},
	}}, &fakeConns{})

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

// A source is "synced" once it's appeared in a run; one that hasn't is uninitialized.
func TestHandleGetProjectMarksSynced(t *testing.T) {
	s := New(context.Background(), &fakeEngine{}, fakeProjects{
		sources: []api.SourceConfig{
			{Key: "ran", Type: "gdoc", Dest: "d"},
			{Key: "fresh", Type: "local", Dest: "d"},
		},
		lastRunReport: api.RunReport{Sources: []api.SourceReport{{Key: "ran"}}},
		lastReportOK:  true,
	}, &fakeConns{})

	req := httptest.NewRequest(http.MethodGet, "/projects/p", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	var got struct {
		Sources []struct {
			Key    string `json:"key"`
			Synced bool   `json:"synced"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, s := range got.Sources {
		m[s.Key] = s.Synced
	}
	if !m["ran"] || m["fresh"] {
		t.Fatalf("synced flags = %+v; want ran=true, fresh=false", m)
	}
}

// GET /projects/{project}/artifacts returns indexed docs with vault-relative paths.
func TestHandleGetArtifacts(t *testing.T) {
	occ := time.Date(2026, 7, 17, 0, 0, 0, 0, time.UTC)
	s := New(context.Background(), &fakeEngine{}, fakeProjects{ids: []string{"axiom"}, artifacts: []api.ArtifactRef{
		{SourceKey: "axiom-calls", SourceType: "readai", Path: "/vault/axiom/raw/transcripts/2026-07/m1.txt", Title: "Sync", OccurredAt: &occ},
	}}, &fakeConns{})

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
