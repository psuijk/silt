package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/psuijk/silt/internal/api"
)

// engine is the consumer-side view of *core.Engine the server needs — declared
// here (not in core) so the server depends on a tiny surface it can fake in
// tests, per "accept interfaces" (§4.5).
type engine interface {
	Run(ctx context.Context, project string, sources []string, dryRun bool, sink api.ProgressSink) (api.RunReport, error)
}

// projects is the slice of the Store the server needs for update-all.
type projects interface {
	ListProjects() ([]api.Project, error)
}

// Server is the serve-layer HTTP adapter (§9). It owns the progress hub and the
// run lifecycle: each trigger starts a background run (one goroutine per run, so
// update-all fans out concurrently — API-rate safety is the engine's per-type gate,
// 0018, not a cap here), drained on shutdown. HTTP handlers are thin: decode,
// delegate to the orchestration methods, encode.
type Server struct {
	ctx    context.Context
	engine engine
	store  projects
	hub    *hub
	mux    *http.ServeMux
	wg     sync.WaitGroup
}

// New wires the server. ctx is the server's lifetime — cancelling it asks in-flight
// runs to stop (then Wait drains them). It owns a fresh hub.
func New(ctx context.Context, e engine, store projects) *Server {
	s := &Server{ctx: ctx, engine: e, store: store, hub: newHub(), mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /trigger", s.handleTrigger)
	s.mux.HandleFunc("POST /update-all", s.handleUpdateAll)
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

func (s *Server) handleTrigger(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Project string `json:"project"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Project == "" {
		http.Error(w, `trigger: body must be {"project":"<id>"}`, http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"runId": s.trigger(req.Project)})
}

func (s *Server) handleUpdateAll(w http.ResponseWriter, _ *http.Request) {
	ids, err := s.updateAll()
	if err != nil {
		http.Error(w, "update-all: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string][]string{"runIds": ids})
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
