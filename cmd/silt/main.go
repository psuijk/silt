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
	"path/filepath"
	"syscall"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/blobs"
	"github.com/psuijk/silt/internal/config"
	"github.com/psuijk/silt/internal/connectors/gdoc"
	"github.com/psuijk/silt/internal/connectors/local"
	"github.com/psuijk/silt/internal/connectors/readai"
	"github.com/psuijk/silt/internal/core"
	"github.com/psuijk/silt/internal/manifests"
	"github.com/psuijk/silt/internal/oauth"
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

	// Manifest writers: the payload format(s) (§4.4). markdown_manifest is the v1
	// built-in; alternates (e.g. a JSON manifest) register here too.
	manifestWriters := api.NewRegistry[api.ManifestWriter]()
	manifestWriters.Register(manifests.Markdown{}.Name(), manifests.Markdown{})

	// readai — the Read.ai connector (M1). Credentials come from env, not project.yml
	// (§10, secrets); the token source is chosen in buildReadaiTokenSource.
	readaiTokens, err := buildReadaiTokenSource(*dbPath)
	if err != nil {
		log.Fatalf("silt: readai token source: %v", err)
	}
	readaiConn := readai.New(&http.Client{Timeout: 30 * time.Second}, readaiTokens)
	connectors.Register(readaiConn.Type(), readaiConn)

	// local — files on disk (content-hash detection, copy into raw/; ADR 0020). No
	// injected deps: it reads the filesystem directly.
	localConn := local.Connector{}
	connectors.Register(localConn.Type(), localConn)

	// gdoc — Google Docs (change-token detection via the Drive `version`; §4.3, M2).
	// Google credentials come from env (§10); the token source is AuthPost (Google uses
	// client_secret_post), unlike readai's AuthBasic.
	gdocTokens, err := buildGoogleTokenSource(*dbPath)
	if err != nil {
		log.Fatalf("silt: google token source: %v", err)
	}
	gdocConn := gdoc.New(&http.Client{Timeout: 30 * time.Second}, gdocTokens)
	connectors.Register(gdocConn.Type(), gdocConn)

	// Per-source-type rate gate (0018): default 4 concurrent calls per API until
	// real per-type limit config exists.
	limiter := core.NewLimiter(nil, 4)

	engine := core.NewEngine(store, blobs.Local{}, connectors, transformers, manifestWriters, limiter)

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

// buildReadaiTokenSource picks the readai credential path from env (§10 — secrets
// never in project.yml). With client creds it returns the auto-refreshing OAuth
// source, persisting the rotating refresh token next to the DB so restarts survive
// (the env refresh token is only the first-boot seed). Fallbacks: a static
// READAI_API_TOKEN (no refresh, ~10 min) for a quick smoke test; else an empty
// static token so readai still registers and pulls fail with a clear auth error
// rather than "no connector".
func buildReadaiTokenSource(dbPath string) (oauth.TokenSource, error) {
	id, secret := os.Getenv("READAI_CLIENT_ID"), os.Getenv("READAI_CLIENT_SECRET")
	if id != "" && secret != "" {
		tokenPath := filepath.Join(filepath.Dir(dbPath), "readai-refresh.json")
		log.Printf("silt: readai using OAuth (refresh token persisted at %s)", tokenPath)
		return oauth.New(oauth.Config{
			Client:       &http.Client{Timeout: 30 * time.Second},
			TokenURL:     "https://authn.read.ai/oauth2/token",
			ClientID:     id,
			ClientSecret: secret,
			Auth:         oauth.AuthBasic, // Read.ai uses client_secret_basic
			SeedRefresh:  os.Getenv("READAI_REFRESH_TOKEN"),
			TokenPath:    tokenPath,
		})
	}
	if t := os.Getenv("READAI_API_TOKEN"); t != "" {
		log.Print("silt: readai using static READAI_API_TOKEN (no refresh; ~10 min)")
		return oauth.StaticToken(t), nil
	}
	log.Print("silt: no Read.ai credentials in env — readai pulls will fail auth")
	return oauth.StaticToken(""), nil
}

// buildGoogleTokenSource picks the Google credential path from env (§10). With a client
// id/secret + seed refresh token it returns the auto-refreshing OAuth source, persisting
// the rotating refresh token next to the DB so restarts survive. Google is a
// pre-registered client using client_secret_post (AuthPost), unlike Read.ai. Fallbacks:
// a static GOOGLE_ACCESS_TOKEN for a quick smoke test; else an empty static token so
// gdoc still registers and pulls fail with a clear auth error rather than "no connector".
//
// The seed refresh token comes from a one-time consent to the Drive read scope
// (drive.readonly) against a Google Cloud OAuth Desktop client — see the M2 setup notes.
func buildGoogleTokenSource(dbPath string) (oauth.TokenSource, error) {
	id, secret := os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET")
	if id != "" && secret != "" {
		tokenPath := filepath.Join(filepath.Dir(dbPath), "google-refresh.json")
		log.Printf("silt: gdoc using OAuth (refresh token persisted at %s)", tokenPath)
		return oauth.New(oauth.Config{
			Client:       &http.Client{Timeout: 30 * time.Second},
			TokenURL:     "https://oauth2.googleapis.com/token",
			ClientID:     id,
			ClientSecret: secret,
			Auth:         oauth.AuthPost, // Google uses client_secret_post
			SeedRefresh:  os.Getenv("GOOGLE_REFRESH_TOKEN"),
			TokenPath:    tokenPath,
		})
	}
	if t := os.Getenv("GOOGLE_ACCESS_TOKEN"); t != "" {
		log.Print("silt: gdoc using static GOOGLE_ACCESS_TOKEN (no refresh; ~1 hr)")
		return oauth.StaticToken(t), nil
	}
	log.Print("silt: no Google credentials in env — gdoc pulls will fail auth")
	return oauth.StaticToken(""), nil
}
