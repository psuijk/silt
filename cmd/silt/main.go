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
	"log/slog"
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
	"github.com/psuijk/silt/internal/oauth"
	"github.com/psuijk/silt/internal/server"
	"github.com/psuijk/silt/internal/store/sqlite"
	"github.com/psuijk/silt/internal/transformers/docx"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dbPath := flag.String("db", "silt.db", "path to the engine's SQLite DB")
	importPath := flag.String("import", "", "path to a project.yml to import into the store on boot (manual config injection)")
	vaultPath := flag.String("vault", "", "vault path for -import (the directory raw/ lives under); required with -import")
	envPath := flag.String("env", ".env", "path to a .env file of KEY=VALUE secrets to load (local dev)")
	flag.Parse()

	// Structured logging to stderr — inherited by the desktop app's terminal in dev, so
	// `cargo run` (or a standalone `make run`) surfaces the engine's run logs. SILT_LOG
	// sets the level (debug|info|warn|error); default info. `debug` turns on the
	// per-window / per-source detail that explains an empty run (e.g. how many items a
	// connector fetched vs. dropped, and why).
	setupLogging(os.Getenv("SILT_LOG"))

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

	// local — files on disk (content-hash detection, copy into raw/; ADR 0020). No
	// injected deps: it reads the filesystem directly.
	localConn := local.Connector{}
	connectors.Register(localConn.Type(), localConn)

	// OAuth connection manager (§10): drives the in-app "connect" flow per provider and
	// owns the swappable token sources connectors read. Client credentials are wired here
	// (never in project.yml); the refresh token is minted by connecting and persisted.
	conns := connect.New(ctx, &http.Client{Timeout: 30 * time.Second}, 3*time.Minute)

	// readai — the Read.ai connector (M1). Connected in-app via dynamic client
	// registration (no console, no env creds); its token source is a SwapSource the
	// manager populates on connect or at boot from a persisted token.
	readaiTokens, err := conns.Register(readaiProvider(*dbPath))
	if err != nil {
		log.Fatalf("silt: register readai provider: %v", err)
	}
	readaiConn := readai.New(&http.Client{Timeout: 30 * time.Second}, readaiTokens)
	connectors.Register(readaiConn.Type(), readaiConn)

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

// readaiProvider describes the Read.ai OAuth connection for the manager (§10). Read.ai
// (Ory/Hydra, OAuth 2.1) supports RFC 7591 dynamic client registration, so there is NO
// console step and no env creds: the app registers itself at connect time (creds are
// then persisted for refresh). Auth is client_secret_basic; scopes cover reading
// meetings + offline access for a refresh token.
func readaiProvider(dbPath string) connect.Provider {
	const (
		authURL     = "https://authn.read.ai/oauth2/auth"
		tokenURL    = "https://authn.read.ai/oauth2/token"
		registerURL = "https://api.read.ai/oauth/register"
	)
	scopes := []string{"offline_access", "meeting:read"}
	return connect.Provider{
		Name: "readai",
		Auth: oauth.AuthCodeConfig{
			AuthURL:  authURL,
			TokenURL: tokenURL,
			Auth:     oauth.AuthBasic, // Read.ai uses client_secret_basic
			Scopes:   scopes,
			Register: oauth.DynamicRegister(&http.Client{Timeout: 30 * time.Second}, registerURL, "silt", scopes),
		},
		TokenURL:  tokenURL,
		TokenPath: filepath.Join(filepath.Dir(dbPath), "readai-refresh.json"),
	}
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

// setupLogging installs a stderr slog handler at the level named by SILT_LOG
// (debug|info|warn|error, default info). Set SILT_LOG=debug in dev to see per-source
// and per-window detail — what each connector fetched, kept, and dropped — which is how
// you tell an empty run apart from a filtered-out one.
func setupLogging(level string) {
	lvl := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))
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
