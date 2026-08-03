package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// engine is the consumer-side view of *core.Engine the server needs — declared
// here (not in core) so the server depends on a tiny surface it can fake in
// tests, per "accept interfaces" (§4.5).
type engine interface {
	Run(ctx context.Context, project string, sources []string, dryRun bool, sink api.ProgressSink) (api.RunReport, error)
	Payload(project string) (string, error)
}

// projectStore is the slice of the Store the server needs: list the registry
// (update-all, the projects list) and read one project's config (its sources).
type projectStore interface {
	ListProjects() ([]api.Project, error)
	LoadConfig(project string) (api.ProjectConfig, error)
	Project(id string) (api.Project, error)                                // vault path (for relative artifact paths)
	ArtifactsForWindow(project string, w api.Window) ([]api.ArtifactRef, error)
	LastRun(project string) (time.Time, bool, error)                       // "last updated"
	RegisterProject(p api.Project) error                                   // config-write (create project)
	SaveConfig(project string, cfg api.ProjectConfig) error                // config-write (add source)
}

// Server is the serve-layer HTTP adapter (§9). It owns the progress hub and the
// run lifecycle: each trigger starts a background run (one goroutine per run, so
// update-all fans out concurrently — API-rate safety is the engine's per-type gate,
// 0018, not a cap here), drained on shutdown. HTTP handlers are thin: decode,
// delegate to the orchestration methods, encode.
type Server struct {
	ctx    context.Context
	engine engine
	store  projectStore
	hub    *hub
	mux    *http.ServeMux
	wg     sync.WaitGroup
}

// New wires the server. ctx is the server's lifetime — cancelling it asks in-flight
// runs to stop (then Wait drains them). It owns a fresh hub.
func New(ctx context.Context, e engine, store projectStore) *Server {
	s := &Server{ctx: ctx, engine: e, store: store, hub: newHub(), mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /projects", s.handleListProjects)     // registry list (UI)
	s.mux.HandleFunc("POST /projects", s.handleCreateProject)   // config-write: create a project
	s.mux.HandleFunc("GET /projects/{project}", s.handleGetProject) // one project + its sources
	s.mux.HandleFunc("GET /projects/{project}/artifacts", s.handleGetArtifacts) // indexed docs
	s.mux.HandleFunc("POST /projects/{project}/sources", s.handleAddSource)     // config-write: add a source
	s.mux.HandleFunc("POST /update/{project}", s.handleUpdate)  // one project
	s.mux.HandleFunc("POST /update", s.handleUpdateAll)         // all projects (omit id)
	s.mux.HandleFunc("GET /payload/{project}", s.handlePayload) // on-demand manifest
	s.mux.HandleFunc("GET /events", s.handleEvents)
}

// Handler exposes the router for cmd/silt to serve (and for httptest).
func (s *Server) Handler() http.Handler { return s.mux }

// --- run orchestration -----------------------------------------------------

// trigger starts one project's run in the background and returns its runID. Runs
// use the server's lifetime context — NOT a request context — so a run outlives
// the HTTP request that triggered it and is cancelled only on shutdown.
func (s *Server) trigger(project string) string {
	runID := newRunID()
	sink := s.hub.sinkFor(project, runID)
	s.wg.Go(func() {
		s.engine.Run(s.ctx, project, nil, false, sink) // whole project; failure is isolated in the report
		// Run-level done signal so the UI can flip a project updating→idle (per-source
		// events alone can't tell "all sources finished" without knowing the count).
		s.hub.publish(event{ProjectID: project, RunID: runID, Kind: kindRunFinished})
	})
	return runID
}

// updateAll triggers a concurrent run for every registered project.
func (s *Server) updateAll() ([]string, error) {
	ps, err := s.store.ListProjects()
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, s.trigger(p.ID))
	}
	return ids, nil
}

// Wait blocks until all in-flight runs finish — for graceful shutdown (cmd/silt
// calls it after cancelling the lifetime context) and tests.
func (s *Server) Wait() { s.wg.Wait() }

// --- handlers --------------------------------------------------------------

// handleUpdate starts a run for one project (POST /update/{project}). The id is a
// path segment, not a body — the router only routes a non-empty segment here
// (/update/ 404s; /update with no id is update-all), so PathValue is always set.
func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{"runId": s.trigger(r.PathValue("project"))})
}

// handleUpdateAll starts a concurrent run for every registered project (POST
// /update — the id-less sibling of handleUpdate).
func (s *Server) handleUpdateAll(w http.ResponseWriter, _ *http.Request) {
	ids, err := s.updateAll()
	if err != nil {
		http.Error(w, "update-all: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string][]string{"runIds": ids})
}

// projectJSON / sourceJSON are the read-model the UI consumes — deliberately small
// and stable, decoupled from the internal api structs.
type projectJSON struct {
	ID        string `json:"id"`
	VaultPath string `json:"vaultPath"`
	UpdatedAt string `json:"updatedAt"` // last run's date (YYYY-MM-DD), "" if never run
}

// lastUpdated formats a project's most recent run date for the UI ("" if never run).
func (s *Server) lastUpdated(project string) string {
	t, ok, err := s.store.LastRun(project)
	if err != nil || !ok {
		return ""
	}
	return t.Format("2006-01-02")
}

type sourceJSON struct {
	Key  string `json:"key"`
	Type string `json:"type"`
	Dest string `json:"dest"`
}

type projectDetailJSON struct {
	ID        string       `json:"id"`
	UpdatedAt string       `json:"updatedAt"`
	Sources   []sourceJSON `json:"sources"`
}

// handleListProjects returns the registry (GET /projects) — the UI's project list.
func (s *Server) handleListProjects(w http.ResponseWriter, _ *http.Request) {
	ps, err := s.store.ListProjects()
	if err != nil {
		http.Error(w, "projects: "+err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]projectJSON, 0, len(ps))
	for _, p := range ps {
		out = append(out, projectJSON{ID: p.ID, VaultPath: p.VaultPath, UpdatedAt: s.lastUpdated(p.ID)})
	}
	writeJSON(w, out)
}

// handleCreateProject registers a new project (POST /projects) from {id, vaultPath} —
// the UI's "New project", the config-write counterpart to the `-import` boot flag. The
// vault must be an existing directory (silt creates raw/ beneath it on the first run);
// a duplicate id is a 409. The project starts with no sources — add them via POST
// /projects/{id}/sources.
func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string `json:"id"`
		VaultPath string `json:"vaultPath"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" || req.VaultPath == "" {
		http.Error(w, `create project: body must be {"id":"…","vaultPath":"…"}`, http.StatusBadRequest)
		return
	}
	if fi, err := os.Stat(req.VaultPath); err != nil || !fi.IsDir() {
		http.Error(w, "create project: vault path must be an existing directory", http.StatusBadRequest)
		return
	}
	if _, err := s.store.Project(req.ID); err == nil { // already registered
		http.Error(w, "create project: id "+req.ID+" already exists", http.StatusConflict)
		return
	}
	if err := s.store.RegisterProject(api.Project{ID: req.ID, VaultPath: req.VaultPath}); err != nil {
		http.Error(w, "create project: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// handleGetProject returns one project's id + its flattened source list (GET
// /projects/{project}) — what the UI shows as a project's rows.
func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.LoadConfig(r.PathValue("project"))
	if err != nil {
		http.Error(w, "project: "+err.Error(), http.StatusInternalServerError)
		return
	}
	out := projectDetailJSON{ID: cfg.ID, UpdatedAt: s.lastUpdated(cfg.ID), Sources: []sourceJSON{}}
	for _, sc := range cfg.Sources() {
		out.Sources = append(out.Sources, sourceJSON{Key: sc.Key, Type: sc.Type, Dest: sc.Dest})
	}
	writeJSON(w, out)
}

type artifactJSON struct {
	Path  string `json:"path"`  // vault-relative, e.g. "raw/transcripts/2026-07/x.txt"
	Title string `json:"title"` // human label (may be empty)
	Type  string `json:"type"`  // source connector type (readai, gdoc, …)
	Date  string `json:"date"`  // OccurredAt (else FetchedAt), YYYY-MM-DD
}

// handleGetArtifacts returns a project's indexed documents (GET /projects/{project}/
// artifacts) — the current raw/ artifact per source item, vault-relative so the UI can
// build the folder tree.
func (s *Server) handleGetArtifacts(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	proj, err := s.store.Project(project)
	if err != nil {
		http.Error(w, "artifacts: "+err.Error(), http.StatusInternalServerError)
		return
	}
	refs, err := s.store.ArtifactsForWindow(project, api.WindowLatest)
	if err != nil {
		http.Error(w, "artifacts: "+err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]artifactJSON, 0, len(refs))
	for _, ref := range refs {
		path := ref.Path
		if rel, err := filepath.Rel(proj.VaultPath, ref.Path); err == nil {
			path = filepath.ToSlash(rel)
		}
		when := ref.FetchedAt
		if ref.OccurredAt != nil {
			when = *ref.OccurredAt
		}
		out = append(out, artifactJSON{Path: path, Title: ref.Title, Type: ref.SourceType, Date: when.Format("2006-01-02")})
	}
	writeJSON(w, out)
}

// handleAddSource adds a readai source to a project's config (POST /projects/{project}/
// sources) and persists it (0013). v1: readai only, minimal validation. The connector's
// own params (folder/since) go into the `config:` block; the source lands in the `dest`
// folder, reusing that folder's layout if it already exists.
func (s *Server) handleAddSource(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	var req struct {
		Key    string            `json:"key"`
		Dest   string            `json:"dest"`
		Type   string            `json:"type"`
		Config map[string]string `json:"config"` // the connector's own config: block
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Key == "" || req.Dest == "" {
		http.Error(w, `add source: body must be {"key":"…","dest":"…","type":"…","config":{…}}`, http.StatusBadRequest)
		return
	}
	if req.Type == "" {
		req.Type = "readai"
	}
	cfg, err := s.store.LoadConfig(project)
	if err != nil {
		http.Error(w, "add source: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// The connector's config: block, kept as a yaml.Node for its own ParseConfig — the
	// server stays connector-agnostic (it never decodes the block itself). Empty config
	// leaves a zero node, which ParseConfig treats as "no config".
	var raw yaml.Node
	if len(req.Config) > 0 {
		if err := raw.Encode(req.Config); err != nil {
			http.Error(w, "add source: encode config: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	src := api.SourceConfig{Key: req.Key, Type: req.Type, Dest: req.Dest, RawConfig: raw}
	addSourceToFolder(&cfg.Raw, req.Dest, src)

	if err := s.store.SaveConfig(project, cfg); err != nil {
		http.Error(w, "add source: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// addSourceToFolder places src under the dest folder block, creating it if absent.
// The source inherits the folder's layout (NameTemplate); a new folder defaults to a
// date-organized layout suited to readai transcripts.
func addSourceToFolder(root *api.FolderConfig, dest string, src api.SourceConfig) {
	for i := range root.Folders {
		if root.Folders[i].Name == dest {
			src.NameTemplate = root.Folders[i].NameTemplate
			root.Folders[i].Sources = append(root.Folders[i].Sources, src)
			return
		}
	}
	src.NameTemplate = "{date:2006-01}/{source_id}.{ext}"
	root.Folders = append(root.Folders, api.FolderConfig{
		Name: dest, NameTemplate: src.NameTemplate, Sources: []api.SourceConfig{src},
	})
}

// handlePayload composes and returns a project's manifest on demand (GET
// /payload/{project}, 0011) — a fresh query result, never a stored file. Read-only.
func (s *Server) handlePayload(w http.ResponseWriter, r *http.Request) {
	text, err := s.engine.Payload(r.PathValue("project"))
	if err != nil {
		http.Error(w, "payload: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// newRunID mints a run's stream-correlation id. It only needs to be unique among
// live runs, so 8 random bytes are ample; it is not persisted or ordered.
func newRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
