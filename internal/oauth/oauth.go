// Package oauth is a small OAuth 2.0 refresh-token client shared by connectors that
// authenticate to an external API (readai, gdoc, …). It keeps a valid access token
// alive from a refresh token — caching, refresh-on-expiry, rotation, and durable
// persistence of the (possibly rotating) refresh token — parameterized by token
// endpoint and client-auth method so different providers reuse it.
package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TokenSource yields a valid Bearer token, refreshing as needed. Connectors depend on
// this seam, not on a concrete source.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed Bearer — a smoke-test path / test injection that never
// refreshes (so it stops working when the token expires).
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }

// AuthMethod selects how client credentials reach the token endpoint.
type AuthMethod int

const (
	AuthBasic AuthMethod = iota // client_secret_basic (Authorization: Basic) — e.g. Read.ai
	AuthPost                    // client_secret_post (client_id/secret in the form body) — e.g. Google
)

// refreshSkew refreshes slightly before the real expiry, so a request that just
// passed the cache check can't race the expiry boundary mid-flight.
const refreshSkew = 30 * time.Second

// Config wires a RefreshSource to a specific provider.
type Config struct {
	Client       *http.Client // nil → http.DefaultClient
	TokenURL     string       // the provider's token endpoint
	ClientID     string
	ClientSecret string
	Auth         AuthMethod
	SeedRefresh  string // initial refresh token (from env, first boot)
	TokenPath    string // persist the (possibly rotating) refresh token here; "" = in-memory only
}

var _ TokenSource = (*RefreshSource)(nil)

// RefreshSource is a TokenSource backed by the OAuth refresh-token grant. It caches
// the short-lived access token and refreshes on demand, adopting a rotated refresh
// token if the provider returns one (Read.ai does; Google doesn't).
//
// Concurrency: silt fires runs concurrently (0018), so several Pulls may call Token at
// once. A single mutex serializes the whole path, so exactly one refresh happens and
// the rest return the freshly-cached token — no stampede, no lost rotation.
type RefreshSource struct {
	cfg     Config
	mu      sync.Mutex
	access  string
	expires time.Time
	refresh string // the current refresh token to present next
}

// New builds a RefreshSource. If TokenPath already holds a persisted refresh token it
// wins over SeedRefresh (so a rotated token survives restarts and the env seed may be
// stale/absent).
func New(cfg Config) (*RefreshSource, error) {
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	refresh := cfg.SeedRefresh
	if cfg.TokenPath != "" {
		persisted, err := loadRefresh(cfg.TokenPath)
		if err != nil {
			return nil, err
		}
		if persisted != "" {
			refresh = persisted
		}
	}
	return &RefreshSource{cfg: cfg, refresh: refresh}, nil
}

// Token returns a valid access token, refreshing when the cached one is absent or
// within refreshSkew of expiry.
func (s *RefreshSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != "" && time.Now().Before(s.expires.Add(-refreshSkew)) {
		return s.access, nil
	}
	if err := s.refreshLocked(ctx); err != nil {
		return "", err
	}
	return s.access, nil
}

// refreshLocked performs the refresh-token grant and updates the cache. The caller
// holds s.mu (hence "Locked").
func (s *RefreshSource) refreshLocked(ctx context.Context) error {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", s.refresh)
	if s.cfg.Auth == AuthPost { // client_secret_post: creds in the body
		form.Set("client_id", s.cfg.ClientID)
		form.Set("client_secret", s.cfg.ClientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("oauth: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if s.cfg.Auth == AuthBasic { // client_secret_basic: Authorization header
		req.SetBasicAuth(s.cfg.ClientID, s.cfg.ClientSecret)
	}

	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return fmt.Errorf("oauth: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("oauth: token endpoint: %s: %s", resp.Status, bytes.TrimSpace(body))
	}

	var tr tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return fmt.Errorf("oauth: decode: %w", err)
	}
	if tr.AccessToken == "" {
		return fmt.Errorf("oauth: token response had no access_token")
	}
	s.access = tr.AccessToken
	s.expires = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	if tr.RefreshToken != "" { // rotation (providers that do it): adopt + persist the new one
		s.refresh = tr.RefreshToken
		// A persist failure is surfaced, not swallowed: an un-saved rotated token is a
		// latent outage — the old token is now invalid, so the next restart would have
		// no working credential.
		if err := s.persist(); err != nil {
			return fmt.Errorf("oauth: persist rotated refresh token: %w", err)
		}
	}
	return nil
}

// persist writes the current refresh token to TokenPath. No-op when TokenPath is empty
// (in-memory mode).
func (s *RefreshSource) persist() error {
	if s.cfg.TokenPath == "" {
		return nil
	}
	return writeRefreshFile(s.cfg.TokenPath, s.refresh)
}

// WriteRefresh durably stores a refresh token at path (atomic temp+rename, 0600 — it is
// a secret). The connect flow calls it to persist a freshly-minted token before handing
// it to a RefreshSource, so the connection survives a restart even before any rotation.
func WriteRefresh(path, token string) error { return writeRefreshFile(path, token) }

// writeRefreshFile is the shared atomic-write behind persist + WriteRefresh.
func writeRefreshFile(path, token string) error {
	data, err := json.Marshal(persistedToken{RefreshToken: token})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".oauth-token-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed away
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// HasRefresh reports whether a persisted refresh token exists at path — used to show a
// provider as already "connected" at boot without exercising the token endpoint.
func HasRefresh(path string) bool {
	tok, err := loadRefresh(path)
	return err == nil && tok != ""
}

// loadRefresh reads a persisted refresh token; a missing file is not an error (first
// boot — the caller falls back to the env seed).
func loadRefresh(tokenPath string) (string, error) {
	data, err := os.ReadFile(tokenPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var p persistedToken
	if err := json.Unmarshal(data, &p); err != nil {
		return "", fmt.Errorf("oauth: parse token file %s: %w", tokenPath, err)
	}
	return p.RefreshToken, nil
}

// persistedToken is the on-disk shape of the durable refresh token.
type persistedToken struct {
	RefreshToken string `json:"refresh_token"`
}

// tokenResponse is the subset of the token endpoint's JSON we consume.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"` // seconds
	RefreshToken string `json:"refresh_token"`
}
