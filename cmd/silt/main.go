// Command silt is the entrypoint for the silt app: it starts the serve-layer HTTP
// server (§9), which triggers ingestion runs and streams their progress. It stays
// thin — wire the injected seams, hand them to the engine + server, and listen.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/blobs"
	"github.com/psuijk/silt/internal/config"
	"github.com/psuijk/silt/internal/connect"
	"github.com/psuijk/silt/internal/connectors/gdoc"
	"github.com/psuijk/silt/internal/connectors/local"
	"github.com/psuijk/silt/internal/connectors/readai"
	"github.com/psuijk/silt/internal/core"
	"github.com/psuijk/silt/internal/manifests"
	"github.com/psuijk/silt/internal/transformers/docx"
	"github.com/psuijk/silt/internal/oauth"
	"github.com/psuijk/silt/internal/server"
	"github.com/psuijk/silt/internal/store/sqlite"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "silt.db", "path to the engine's SQLite DB")
	importPath := flag.String("import", "", "path to a project.yml to import into the store on boot (manual config injection)")
	vaultPath := flag.String("vault", "", "vault path for -import (the directory raw/ lives under); required with -import")
	envPath := flag.String("env", ".env", "path to a .env file of KEY=VALUE secrets to load (local dev)")
	flag.Parse()

	// Load secrets (client ids/secrets) from a gitignored .env so they don't have to be
	// exported by hand each launch. Real environment variables still win.
	loadDotEnv(*envPath)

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

	// Built-in transformers (§4.2). docx_to_md is the native Word→markdown converter;
	// the seam stays open for user/exec transforms. defaultTransforms wires the obvious
	// conversions to run automatically when a source declares none — a downloaded or
	// on-disk .docx becomes markdown without the user configuring anything.
	transformers.Register(docx.Transformer{}.Name(), docx.Transformer{})
	defaultTransforms := map[string]string{docx.DocxMIME: docx.Transformer{}.Name()}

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

	// OAuth connection manager (§10): drives the in-app "connect" flow per provider and
	// owns the swappable token sources connectors read. Client credentials are wired here
	// (never in project.yml); the refresh token is minted by connecting and persisted.
	conns := connect.New(ctx, &http.Client{Timeout: 30 * time.Second}, 3*time.Minute)

	// gdoc — Google Docs (change-token detection via the Drive `version`; §4.3, M2). Its
	// token source is a SwapSource the manager populates on connect (or at boot from a
	// persisted token); Google uses client_secret_post (AuthPost), unlike readai.
	gdocTokens, err := conns.Register(googleProvider(*dbPath))
	if err != nil {
		log.Fatalf("silt: register google provider: %v", err)
	}
	gdocConn := gdoc.New(&http.Client{Timeout: 30 * time.Second}, gdocTokens)
	connectors.Register(gdocConn.Type(), gdocConn)

	// Per-source-type rate gate (0018): default 4 concurrent calls per API until
	// real per-type limit config exists.
	limiter := core.NewLimiter(nil, 4)

	engine := core.NewEngine(store, blobs.Local{}, connectors, transformers, manifestWriters, limiter, defaultTransforms)

	// --- the serve adapter + its HTTP router ---
	srv := server.New(ctx, engine, store, conns)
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

// loadDotEnv loads KEY=VALUE pairs from a .env file into the process environment, so
// local secrets (OAuth client ids/secrets) live in one gitignored file instead of being
// exported by hand each launch. Real environment variables win — an already-set var is
// never overwritten — and a missing file is a silent no-op. Supports `#` comments, a
// leading `export `, and surrounding quotes. Not for production secret management.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return // no .env → nothing to load
	}
	defer f.Close()

	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if key != "" && os.Getenv(key) == "" { // real env takes precedence
			os.Setenv(key, val)
			n++
		}
	}
	log.Printf("silt: loaded %d var(s) from %s", n, path)
}

// googleProvider describes the Google Docs OAuth connection for the manager (§10): a
// Desktop-app client (id/secret from env for now — embedding vs in-app entry is a later
// call), the Drive read-only scope, and where its rotating refresh token persists (next
// to the DB, so a connection survives restarts). access_type=offline + prompt=consent
// are what make Google return a refresh token at all.
func googleProvider(dbPath string) connect.Provider {
	const tokenURL = "https://oauth2.googleapis.com/token"
	return connect.Provider{
		Name: "gdoc",
		Auth: oauth.AuthCodeConfig{
			AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:     tokenURL,
			ClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
			ClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
			Auth:         oauth.AuthPost, // Google uses client_secret_post
			Scopes:       []string{"https://www.googleapis.com/auth/drive.readonly"},
			AuthParams:   map[string]string{"access_type": "offline", "prompt": "consent"},
		},
		TokenURL:  tokenURL,
		TokenPath: filepath.Join(filepath.Dir(dbPath), "google-refresh.json"),
	}
}
