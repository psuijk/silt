// Command silt is the entrypoint for the silt app: it starts the serve-layer HTTP
// server (§9), which triggers ingestion runs and streams their progress. It stays
// thin — wire the injected seams, hand them to the engine + server, and listen.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/blobs"
	"github.com/psuijk/silt/internal/config"
	"github.com/psuijk/silt/internal/connectors/readai"
	"github.com/psuijk/silt/internal/core"
	"github.com/psuijk/silt/internal/server"
	"github.com/psuijk/silt/internal/store/sqlite"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "silt.db", "path to the engine's SQLite DB")
	importPath := flag.String("import", "", "path to a project.yml to import into the store on boot (manual config injection)")
	vaultPath := flag.String("vault", "", "vault path for -import (the directory raw/ lives under); required with -import")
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

	// Manual config injection (no config-write UI yet): import a project.yml so a
	// project exists to trigger. A bootstrap affordance for testing, not the v1 UI.
	if *importPath != "" {
		if err := importConfig(store, *importPath, *vaultPath); err != nil {
			log.Fatalf("silt: import %s: %v", *importPath, err)
		}
	}

	// Seam registries. Connectors are registered EXPLICITLY here — NOT via init()
	// self-registration — because they carry injected dependencies (readai needs an
	// HTTP client + a token source), and the composition root is where those wire up.
	connectors := api.NewRegistry[api.Connector]()
	transformers := api.NewRegistry[api.Transformer]()

	// readai — the Read.ai connector (M1). Its Bearer comes from env, not project.yml
	// (§10, secrets). StaticToken does NOT refresh, so this is a ~10-min smoke-test
	// path until the OAuth client lands; an absent token is a run-time auth failure
	// (logged now), not a missing connector.
	readaiToken := os.Getenv("READAI_API_TOKEN")
	if readaiToken == "" {
		log.Print("silt: READAI_API_TOKEN not set — readai pulls will fail auth until it is")
	}
	readaiConn := readai.New(&http.Client{Timeout: 30 * time.Second}, readai.StaticToken(readaiToken))
	connectors.Register(readaiConn.Type(), readaiConn)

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

// importConfig loads a project.yml into the store: parse -> register the vault (once)
// -> save the config. It lets us inject a project without a config-write UI. It is
// idempotent: an already-registered project keeps its vault and just has its config
// overwritten (so re-importing after an edit works).
func importConfig(store *sqlite.Store, ymlPath, vault string) error {
	if vault == "" {
		return fmt.Errorf("-vault is required with -import")
	}
	data, err := os.ReadFile(ymlPath)
	if err != nil {
		return err
	}
	cfg, err := config.Parse(data)
	if err != nil {
		return err
	}
	if _, err := store.Project(cfg.ID); err != nil { // not registered yet → register the vault
		if err := store.RegisterProject(api.Project{ID: cfg.ID, VaultPath: vault}); err != nil {
			return err
		}
	}
	if err := store.SaveConfig(cfg.ID, cfg); err != nil {
		return err
	}
	log.Printf("silt: imported project %q (vault %s)", cfg.ID, vault)
	return nil
}
