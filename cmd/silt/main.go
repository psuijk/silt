// Command silt is the entrypoint for the silt app: it starts the serve-layer HTTP
// server (§9), which triggers ingestion runs and streams their progress. It stays
// thin — wire the injected seams, hand them to the engine + server, and listen.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/blobs"
	"github.com/psuijk/silt/internal/core"
	"github.com/psuijk/silt/internal/server"
	"github.com/psuijk/silt/internal/store/sqlite"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "silt.db", "path to the engine's SQLite DB")
	flag.Parse()

	// ctx is the server's lifetime: cancelled on SIGINT/SIGTERM. Runs are bound to
	// it, so a signal cancels in-flight runs; we then drain them below.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// --- wire the engine's injected seams (§4.5) ---
	store, err := sqlite.Open(*dbPath)
	if err != nil {
		log.Fatalf("silt: open store: %v", err)
	}
	defer store.Close()

	// Connectors/transformers self-register via init() (§4.6). None exist yet
	// (M1 = the first connector), so these registries are empty for now — the
	// server runs, but a triggered run reports "no connector for type …".
	connectors := api.NewRegistry[api.Connector]()
	transformers := api.NewRegistry[api.Transformer]()

	// Per-source-type rate gate (0018): default 4 concurrent calls per API until
	// real per-type limit config exists.
	limiter := core.NewLimiter(nil, 4)

	engine := core.NewEngine(store, blobs.Local{}, connectors, transformers, limiter)

	// --- the serve adapter + its HTTP router ---
	srv := server.New(ctx, engine, store)
	httpServer := &http.Server{Addr: *addr, Handler: srv.Handler()}

	// Start listening in the background (the `app.listen(addr)` equivalent).
	go func() {
		log.Printf("silt: listening on %s", *addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("silt: serve: %v", err)
		}
	}()

	// Block until a signal cancels ctx, then shut down: stop accepting requests,
	// then drain in-flight runs.
	<-ctx.Done()
	log.Print("silt: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("silt: http shutdown: %v", err)
	}
	srv.Wait()
	log.Print("silt: stopped")
}
