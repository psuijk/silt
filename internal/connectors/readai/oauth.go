package readai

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

// tokenURL is Read.ai's OAuth token endpoint — a different host from the API.
const tokenURL = "https://authn.read.ai/oauth2/token"

// refreshSkew refreshes slightly before the real expiry, so a request that just
// passed the cache check can't race the ~10-minute boundary mid-flight.
const refreshSkew = 30 * time.Second

var _ TokenSource = (*OAuthTokenSource)(nil)

// OAuthTokenSource implements TokenSource via the OAuth 2.1 refresh-token grant
// (§ auth). It caches the short-lived access token and refreshes on demand,
// rotating the refresh token as Read.ai requires (each grant returns a new one).
//
// Concurrency: silt fires runs concurrently (0018), so several Pulls may call Token
// at once. A single mutex serializes the whole path, so exactly one refresh happens
// and the rest return the freshly-cached token — no thundering herd of refreshes,
// and no lost rotation.
type OAuthTokenSource struct {
	http         *http.Client
	clientID     string
	clientSecret string

	tokenPath string // where the rotating refresh token is persisted ("" = in-memory only)

	mu      sync.Mutex
	access  string
	expires time.Time
	refresh string // rotates on every grant; the current one to present next
}

// NewOAuthTokenSource builds the source. seedRefresh is the initial refresh token
// (from env, used on the very first boot). If tokenPath is set and already holds a
// persisted token, THAT wins over the seed — so after the first rotation the durable
// token is authoritative and the env seed may be stale/absent. tokenPath "" keeps it
// in-memory only. A nil client defaults to http.DefaultClient.
func NewOAuthTokenSource(client *http.Client, clientID, clientSecret, seedRefresh, tokenPath string) (*OAuthTokenSource, error) {
	if client == nil {
		client = http.DefaultClient
	}
	refresh := seedRefresh
	if tokenPath != "" {
		persisted, err := loadRefresh(tokenPath)
		if err != nil {
			return nil, err
		}
		if persisted != "" {
			refresh = persisted
		}
	}
	return &OAuthTokenSource{http: client, clientID: clientID, clientSecret: clientSecret, refresh: refresh, tokenPath: tokenPath}, nil
}

// Token returns a valid access token, refreshing (and rotating the refresh token)
// when the cached one is absent or within refreshSkew of expiry.
func (s *OAuthTokenSource) Token(ctx context.Context) (string, error) {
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
func (s *OAuthTokenSource) refreshLocked(ctx context.Context) error {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", s.refresh)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("readai oauth: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(s.clientID, s.clientSecret) // client_secret_basic

	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("readai oauth: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("readai oauth: token endpoint: %s: %s", resp.Status, bytes.TrimSpace(body))
	}

	var tr tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return fmt.Errorf("readai oauth: decode: %w", err)
	}
	if tr.AccessToken == "" {
		return fmt.Errorf("readai oauth: token response had no access_token")
	}
	s.access = tr.AccessToken
	s.expires = time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	if tr.RefreshToken != "" { // rotation: adopt the new refresh token for next time
		s.refresh = tr.RefreshToken
		// Persist it durably. A failure here is surfaced (not swallowed): an
		// un-saved rotated token is a latent outage — the old token is now invalid,
		// so the NEXT restart would have no working credential. Better to fail loud.
		if err := s.persist(); err != nil {
			return fmt.Errorf("readai oauth: persist rotated refresh token: %w", err)
		}
	}
	return nil
}

// persist writes the current refresh token to tokenPath (atomic temp+rename, 0600 —
// it is a secret). No-op when tokenPath is empty (in-memory mode).
func (s *OAuthTokenSource) persist() error {
	if s.tokenPath == "" {
		return nil
	}
	data, err := json.Marshal(persistedToken{RefreshToken: s.refresh})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.tokenPath), ".readai-token-*")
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
	return os.Rename(tmpName, s.tokenPath)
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
		return "", fmt.Errorf("readai oauth: parse token file %s: %w", tokenPath, err)
	}
	return p.RefreshToken, nil
}

// persistedToken is the on-disk shape of the durable refresh token.
type persistedToken struct {
	RefreshToken string `json:"refresh_token"`
}

// tokenResponse is the subset of the OAuth token endpoint's JSON we consume.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int    `json:"expires_in"` // seconds (~599 for Read.ai)
	RefreshToken string `json:"refresh_token"`
}
