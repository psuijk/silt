package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
	PendingStatus(project string) (api.PendingStatus, error) // MCP silt_status
	PendingPayload(project string) (string, api.Seq, error)  // MCP silt_get_payload (text + ack mark)
	Ack(project string, mark api.Seq) error                  // MCP silt_ack_ingested
}

// projectStore is the slice of the Store the server needs: list the registry
// (update-all, the projects list) and read one project's config (its sources).
type projectStore interface {
	ListProjects() ([]api.Project, error)
	LoadConfig(project string) (api.ProjectConfig, error)
	Project(id string) (api.Project, error) // vault path (for relative artifact paths)
	ArtifactsForWindow(project string, w api.Window) ([]api.ArtifactRef, error)
	LastRun(project string) (time.Time, bool, error)           // "last updated"
	LastRunReport(project string) (api.RunReport, bool, error) // last run's per-source outcomes
	RegisterProject(p api.Project) error                       // config-write (create project)
	SaveConfig(project string, cfg api.ProjectConfig) error    // config-write (add source)
	DeleteProject(id string) error                             // remove a project + its data
	DeleteSourceData(project, sourceKey string) error          // remove a source's index + cursor
}

// connections is the slice of the OAuth connection manager the server needs: list each
// provider's auth state and begin a provider's connect (returning the consent URL for
// the client to open; §10).
type connections interface {
	List() []api.Connection
	Begin(provider string) (authorizeURL string, err error)
	Disconnect(provider string) error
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
	conns  connections
	hub    *hub
	mux    *http.ServeMux
	wg     sync.WaitGroup
}

// New wires the server. ctx is the server's lifetime — cancelling it asks in-flight
// runs to stop (then Wait drains them). conns is the OAuth connection manager. It owns a
// fresh hub.
func New(ctx context.Context, e engine, store projectStore, conns connections) *Server {
	s := &Server{ctx: ctx, engine: e, store: store, conns: conns, hub: newHub(), mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /projects", s.handleListProjects)                            // registry list (UI)
	s.mux.HandleFunc("POST /projects", s.handleCreateProject)                          // config-write: create a project
	s.mux.HandleFunc("GET /projects/{project}", s.handleGetProject)                    // one project + its sources
	s.mux.HandleFunc("DELETE /projects/{project}", s.handleDeleteProject)              // remove a project + its data
	s.mux.HandleFunc("GET /projects/{project}/artifacts", s.handleGetArtifacts)        // indexed docs
	s.mux.HandleFunc("GET /projects/{project}/lastrun", s.handleLastRun)               // last run's per-source outcomes
	s.mux.HandleFunc("POST /projects/{project}/sources", s.handleAddSource)            // config-write: add a source
	s.mux.HandleFunc("DELETE /projects/{project}/sources/{key}", s.handleDeleteSource) // remove a source
	s.mux.HandleFunc("GET /connections", s.handleListConnections)                      // integration auth state
	s.mux.HandleFunc("POST /connect/{provider}", s.handleConnect)                      // run a provider's OAuth connect
	s.mux.HandleFunc("DELETE /connect/{provider}", s.handleDisconnect)                 // clear a provider's connection
	s.mux.HandleFunc("POST /update/{project}", s.handleUpdate)                         // one project
	s.mux.HandleFunc("POST /update", s.handleUpdateAll)                                // all projects (omit id)
	s.mux.HandleFunc("GET /payload/{project}", s.handlePayload)                        // on-demand manifest
	s.mux.HandleFunc("POST /projects/{project}/mcp-config", s.handleWireMCP)           // merge silt into the vault's .mcp.json
	s.mux.HandleFunc("GET /events", s.handleEvents)
	s.mux.HandleFunc("/mcp", s.handleMCP) // agent-facing MCP over streamable HTTP (0021); all methods, GET→405 inside
}

// Handler exposes the router for cmd/silt to serve (and for httptest).
func (s *Server) Handler() http.Handler { return s.mux }

// --- run orchestration -----------------------------------------------------

// trigger starts one project's run in the background and returns its runID. Runs
// use the server's lifetime context — NOT a request context — so a run outlives
// the HTTP request that triggered it and is cancelled only on shutdown.
func (s *Server) trigger(project string) string {
	// Self-heal the vault's silt.md: projects created before the marker existed (or with
	// a deleted one) get wired on their next update, no manual step. Create-if-missing so
	// we never clobber a marker a user has edited; best-effort — a failure never blocks
	// the run.
	if p, err := s.store.Project(project); err == nil {
		if _, statErr := os.Stat(filepath.Join(p.VaultPath, "silt.md")); os.IsNotExist(statErr) {
			if err := writeSiltMarker(p.VaultPath, project); err != nil {
				slog.Warn("run: create silt.md", "project", project, "err", err)
			}
		}
	}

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

// connectionJSON is the UI read-model for one integration's auth state.
type connectionJSON struct {
	Provider   string `json:"provider"`
	Connected  bool   `json:"connected"`
	Connecting bool   `json:"connecting"`
	Error      string `json:"error,omitempty"`
}

// handleListConnections returns each integration's auth state (GET /connections) — what
// the connections UI renders as connected / connecting / Connect, plus the last error.
func (s *Server) handleListConnections(w http.ResponseWriter, _ *http.Request) {
	cons := s.conns.List()
	out := make([]connectionJSON, 0, len(cons))
	for _, c := range cons {
		out = append(out, connectionJSON{Provider: c.Provider, Connected: c.Connected, Connecting: c.Connecting, Error: c.Error})
	}
	writeJSON(w, out)
}

// handleConnect begins a provider's OAuth connect (POST /connect/{provider}) and returns
// the consent URL for the CLIENT to open in the user's browser. The redirect is awaited
// server-side in the background; the client polls GET /connections for the result. A
// begin failure (e.g. already connecting, listener bind) is a 502.
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("provider")
	authURL, err := s.conns.Begin(provider)
	if err != nil {
		http.Error(w, "connect: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"authorizeUrl": authURL})
}

// handleDisconnect clears a provider's connection (DELETE /connect/{provider}).
func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := s.conns.Disconnect(r.PathValue("provider")); err != nil {
		http.Error(w, "disconnect: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteProject removes a project and all its data (DELETE /projects/{project}).
// The vault's raw/ files on disk are left in place.
func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteProject(r.PathValue("project")); err != nil {
		http.Error(w, "delete project: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteSource removes a source from a project (DELETE /projects/{project}/sources/
// {key}): drops it from the config and deletes its index + cursor. raw/ files are left.
func (s *Server) handleDeleteSource(w http.ResponseWriter, r *http.Request) {
	project, key := r.PathValue("project"), r.PathValue("key")
	cfg, err := s.store.LoadConfig(project)
	if err != nil {
		http.Error(w, "delete source: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if !removeSource(&cfg.Raw, key) {
		http.Error(w, "delete source: no source "+key+" in this project", http.StatusNotFound)
		return
	}
	if err := s.store.SaveConfig(project, cfg); err != nil {
		http.Error(w, "delete source: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := s.store.DeleteSourceData(project, key); err != nil {
		http.Error(w, "delete source: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removeSource deletes the source with the given key from anywhere in the folder tree,
// reporting whether it was found.
func removeSource(root *api.FolderConfig, key string) bool {
	found := false
	var walk func(*api.FolderConfig)
	walk = func(f *api.FolderConfig) {
		kept := f.Sources[:0]
		for _, src := range f.Sources {
			if src.Key == key {
				found = true
				continue
			}
			kept = append(kept, src)
		}
		f.Sources = kept
		for i := range f.Folders {
			walk(&f.Folders[i])
		}
	}
	walk(root)
	return found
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
	Key    string `json:"key"`
	Type   string `json:"type"`
	Dest   string `json:"dest"`
	Synced bool   `json:"synced"` // has been through a run; false = never synced (uninitialized)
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
	// Drop a silt.md at the vault root so an agent working in the vault can learn its
	// project id (0011/0021's identity leg) — the app's stand-in for `silt init`.
	// Non-fatal: the project is already registered and usable; a marker-write failure is
	// logged, not surfaced as a failed creation.
	if err := writeSiltMarker(req.VaultPath, req.ID); err != nil {
		slog.Warn("create project: write silt.md", "project", req.ID, "err", err)
	}
	w.WriteHeader(http.StatusCreated)
}

// siltMarkerTemplate is the vault-root silt.md: the project's identity for an agent, plus
// a one-line pointer to the tool workflow. %s is the project id.
const siltMarkerTemplate = `# silt

This vault is managed by **silt** — it keeps ` + "`raw/`" + ` current from your connected
sources and reports what changed for your agent to merge into ` + "`wiki/`" + `.

- **project id:** ` + "`%s`" + `

Your agent works with silt through the ` + "`silt_*`" + ` MCP tools (wired via ` + "`.mcp.json`" + `);
pass the project id above as their ` + "`project`" + ` argument. On interaction call
` + "`silt_status`" + `; to ingest, ` + "`silt_get_payload`" + ` → merge into ` + "`wiki/`" + ` → ` + "`silt_ack_ingested`" + `.
`

// writeSiltMarker writes silt.md at the vault root recording the project id — the
// vault-local identity an agent reads to know which project to name in silt_* calls. It
// overwrites any existing marker (the store's id is the source of truth).
func writeSiltMarker(vaultPath, id string) error {
	content := fmt.Sprintf(siltMarkerTemplate, id)
	return os.WriteFile(filepath.Join(vaultPath, "silt.md"), []byte(content), 0o644)
}

// mcpEndpointURL is where silt serves MCP (the :8080 mount + the app's copyable snippet).
// Local/desktop only — a cloud deployment's clients paste their own URL.
const mcpEndpointURL = "http://localhost:8080/mcp"

// handleWireMCP adds silt to a vault's .mcp.json on explicit request (POST
// /projects/{project}/mcp-config) — the deliberate "wire this vault to my agent" action.
// It is a per-vault write (unlike the global copy-snippet), so it lives on a project.
func (s *Server) handleWireMCP(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.Project(r.PathValue("project"))
	if err != nil {
		http.Error(w, "wire mcp: "+err.Error(), http.StatusNotFound)
		return
	}
	outcome, err := mergeMCPConfig(p.VaultPath)
	if err != nil {
		// The main failure is an existing but unparseable .mcp.json — a 409 so the UI can
		// tell the user to paste the snippet by hand instead of us mangling their file.
		http.Error(w, "wire mcp: "+err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, map[string]string{"outcome": outcome, "path": filepath.Join(p.VaultPath, ".mcp.json")})
}

// mergeMCPConfig adds (or updates) silt's entry in the vault's .mcp.json WITHOUT touching
// any other MCP server the user has configured — the careful, non-destructive merge. It
// returns "created" (no file yet) or "merged" (added/updated the silt key in place). If
// an existing .mcp.json can't be parsed as JSON, it refuses to write and returns an error
// rather than risk clobbering the user's config — they can paste the snippet by hand.
func mergeMCPConfig(vaultPath string) (string, error) {
	path := filepath.Join(vaultPath, ".mcp.json")

	root := map[string]any{}
	outcome := "created"
	switch b, err := os.ReadFile(path); {
	case err == nil:
		if e := json.Unmarshal(b, &root); e != nil {
			return "", fmt.Errorf(".mcp.json exists but isn't valid JSON — add the silt server by hand")
		}
		outcome = "merged"
	case !os.IsNotExist(err):
		return "", err // a real read error (permissions, etc.), not just "absent"
	}

	// Touch only mcpServers.silt; preserve every other server and top-level key.
	servers, _ := root["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers["silt"] = map[string]any{"type": "http", "url": mcpEndpointURL}
	root["mcpServers"] = servers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		return "", err
	}
	return outcome, nil
}

// handleGetProject returns one project's id + its flattened source list (GET
// /projects/{project}) — what the UI shows as a project's rows. Each source is marked
// synced once it has been through a run (a freshly-added source hasn't; the UI flags it
// "uninitialized" so the user knows to hit Update).
func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	cfg, err := s.store.LoadConfig(project)
	if err != nil {
		http.Error(w, "project: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Update runs ALL sources, so any source that has ever run appears in the last run's
	// report; a source not in it has never been synced.
	ran := map[string]bool{}
	if rep, ok, err := s.store.LastRunReport(project); err == nil && ok {
		for _, sr := range rep.Sources {
			ran[sr.Key] = true
		}
	}

	out := projectDetailJSON{ID: cfg.ID, UpdatedAt: s.lastUpdated(cfg.ID), Sources: []sourceJSON{}}
	for _, sc := range cfg.Sources() {
		out.Sources = append(out.Sources, sourceJSON{Key: sc.Key, Type: sc.Type, Dest: sc.Dest, Synced: ran[sc.Key]})
	}
	writeJSON(w, out)
}

type artifactJSON struct {
	Path      string `json:"path"`      // vault-relative, e.g. "raw/transcripts/2026-07/x.txt"
	Title     string `json:"title"`     // human label (may be empty)
	Type      string `json:"type"`      // source connector type (readai, gdoc, …)
	SourceKey string `json:"sourceKey"` // owning source key (for per-source actions)
	Date      string `json:"date"`      // OccurredAt (else FetchedAt), YYYY-MM-DD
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
		out = append(out, artifactJSON{Path: path, Title: ref.Title, Type: ref.SourceType, SourceKey: ref.SourceKey, Date: when.Format("2006-01-02")})
	}
	writeJSON(w, out)
}

// runOutcomeJSON is the UI read-model for one source's result in the last run.
type runOutcomeJSON struct {
	Source  string   `json:"source"`
	Written int      `json:"written"`
	Pulled  int      `json:"pulled"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors"`
}

// handleLastRun returns the most recent run's per-source outcomes (GET /projects/
// {project}/lastrun) — counts + any errors, read from run history so it survives a
// restart. An empty array means the project has never run.
func (s *Server) handleLastRun(w http.ResponseWriter, r *http.Request) {
	rep, ok, err := s.store.LastRunReport(r.PathValue("project"))
	if err != nil {
		http.Error(w, "lastrun: "+err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]runOutcomeJSON, 0)
	if ok {
		for _, sr := range rep.Sources {
			out = append(out, runOutcomeJSON{Source: sr.Key, Written: sr.Written, Pulled: sr.Pulled, Failed: sr.Failed, Errors: sr.Errors})
		}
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Dest == "" {
		http.Error(w, `add source: body must be {"dest":"…","type":"…","config":{…}}`, http.StatusBadRequest)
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

	// The key is the source's internal identity (owns its artifacts via source_key) — it
	// must be unique in the project but isn't something the user should have to invent, so
	// the UI omits it and we derive a unique one. An explicitly-provided key must not
	// collide.
	if req.Key == "" {
		req.Key = uniqueSourceKey(cfg, req.Type, req.Dest, req.Config)
	} else {
		for _, sc := range cfg.Sources() {
			if sc.Key == req.Key {
				http.Error(w, "add source: key "+req.Key+" already exists in this project", http.StatusConflict)
				return
			}
		}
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

// layoutForType is the default raw/ naming for a UI-added source, chosen by connector
// type. Date-based sources (readai transcripts) organize into month folders keyed by
// their source id; document sources (gdoc, local, …) are named by the document's title
// with no date folder — a date subfolder makes sense for a stream of meetings, not for
// a single named doc.
func layoutForType(typ string) string {
	switch typ {
	case "readai":
		return "{date:2006-01}/{source_id}.{ext}"
	default:
		return "{title}.{ext}"
	}
}

// addSourceToFolder places src under the dest folder block, creating it if absent. Each
// source gets the layout appropriate to its own type (not the folder's), so a document
// source never inherits a transcript folder's date layout. New folders carry no
// folder-level template — sources bring their own.
func addSourceToFolder(root *api.FolderConfig, dest string, src api.SourceConfig) {
	src.NameTemplate = layoutForType(src.Type)
	for i := range root.Folders {
		if root.Folders[i].Name == dest {
			root.Folders[i].Sources = append(root.Folders[i].Sources, src)
			return
		}
	}
	root.Folders = append(root.Folders, api.FolderConfig{
		Name: dest, Sources: []api.SourceConfig{src},
	})
}

var keySlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// uniqueSourceKey derives a readable, project-unique source key so the user doesn't have
// to invent one. The base is the most meaningful label available (a readai folder scope,
// else the vault folder, else the type), slugged; collisions get a numeric suffix.
func uniqueSourceKey(cfg api.ProjectConfig, typ, dest string, config map[string]string) string {
	base := typ
	if f := config["folder"]; f != "" { // readai folder scope is the best label
		base = f
	} else if dest != "" {
		base = dest
	}
	base = keySlugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(base)), "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = typ
	}

	taken := map[string]bool{}
	for _, sc := range cfg.Sources() {
		taken[sc.Key] = true
	}
	key := base
	for i := 2; taken[key]; i++ {
		key = fmt.Sprintf("%s-%d", base, i)
	}
	return key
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
