// Package connect is the serve-layer OAuth connection manager: it drives the one-time
// "connect" (authorization-code flow) for each external provider, persists the minted
// refresh token, and hot-swaps a live RefreshSource into the connector's token seam so
// pulls start working without a restart (§10). Client credentials never touch
// project.yml — they are wired in at the composition root.
package connect

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/oauth"
)

// Provider describes one connectable integration: how to run its authorization-code
// flow, how it refreshes afterward, and where its refresh token persists.
type Provider struct {
	Name      string               // provider key ("gdoc", "readai")
	Auth      oauth.AuthCodeConfig // authorize + token endpoints, client creds, scopes
	TokenURL  string               // token endpoint for the ongoing refresh grant
	TokenPath string               // where the (rotating) refresh token persists
}

// registered pairs a provider with the SwapSource its connector reads. The SwapSource is
// created at Register time (so wiring can hand it to the connector) and populated either
// at boot from a persisted token or later by Connect. mu guards the connect status
// (connecting + lastErr) so List can report it and a second connect is rejected.
type registered struct {
	p   Provider
	src *oauth.SwapSource

	mu         sync.Mutex
	connecting bool
	lastErr    string
}

// Manager owns the provider registry and orchestrates connects. It is safe for
// concurrent use.
type Manager struct {
	mu        sync.RWMutex
	providers map[string]*registered
	client    *http.Client
	timeout   time.Duration   // per-connect ceiling (consent must finish within)
	ctx       context.Context // base ctx for background waiters (shutdown cancels them)
}

// New builds a Manager. ctx bounds background connect waiters (cancel it on shutdown);
// client is used for the token exchange + refreshes.
func New(ctx context.Context, client *http.Client, connectTimeout time.Duration) *Manager {
	if client == nil {
		client = http.DefaultClient
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &Manager{
		providers: map[string]*registered{},
		client:    client,
		timeout:   connectTimeout,
		ctx:       ctx,
	}
}

// Register adds a provider and returns the SwapSource its connector should use as its
// TokenSource. If a refresh token is already persisted (a prior connect), it loads a
// live RefreshSource immediately so the provider boots "connected".
func (m *Manager) Register(p Provider) (*oauth.SwapSource, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.providers[p.Name]; dup {
		return nil, fmt.Errorf("connect: provider %q already registered", p.Name)
	}
	reg := &registered{p: p, src: &oauth.SwapSource{}}
	if oauth.HasRefresh(p.TokenPath) { // reconnect from disk
		// Boot: pass the provider's static creds (empty for a dynamic provider like
		// Read.ai); oauth.New loads the persisted creds + refresh from TokenPath.
		src, err := m.refreshSource(p, p.Auth.ClientID, p.Auth.ClientSecret, "")
		if err != nil {
			return nil, err
		}
		reg.src.Set(src)
	}
	m.providers[p.Name] = reg
	return reg.src, nil
}

// List reports each provider's connection state, sorted by name (stable UI order).
func (m *Manager) List() []api.Connection {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]api.Connection, 0, len(m.providers))
	for name, reg := range m.providers {
		reg.mu.Lock()
		connecting, lastErr := reg.connecting, reg.lastErr
		reg.mu.Unlock()
		out = append(out, api.Connection{
			Provider:   name,
			Connected:  reg.src.Connected(),
			Connecting: connecting,
			Error:      lastErr,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

// Begin starts a provider's authorization-code flow and returns the consent URL for the
// CLIENT to open in the user's browser (the desktop app, not the server — so consent
// lands in the real default browser). The browser redirect is awaited in the background;
// on success the minted refresh token is persisted and a live RefreshSource is swapped
// into the connector's seam (so the client sees "connected" by polling List). Only one
// connect per provider runs at a time.
func (m *Manager) Begin(provider string) (string, error) {
	m.mu.RLock()
	reg, ok := m.providers[provider]
	m.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("connect: unknown provider %q", provider)
	}
	reg.mu.Lock()
	if reg.connecting {
		reg.mu.Unlock()
		return "", fmt.Errorf("connect: %q is already connecting", provider)
	}
	reg.connecting = true
	reg.lastErr = ""
	reg.mu.Unlock()

	// fail records a terminal connect error (surfaced via List) and clears the in-flight
	// flag. log too, so it also lands in the engine's terminal output.
	fail := func(err error) {
		log.Printf("silt: connect %q: %v", provider, err)
		reg.mu.Lock()
		reg.connecting = false
		reg.lastErr = err.Error()
		reg.mu.Unlock()
	}

	auth := reg.p.Auth
	auth.Client = m.client
	// Begin binds the loopback listener and (for dynamic-registration providers) registers
	// the client — a quick network call bounded separately from the consent wait.
	regCtx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
	pa, err := auth.Begin(regCtx)
	cancel()
	if err != nil {
		err = fmt.Errorf("connect %q: %w", provider, err)
		fail(err)
		return "", err
	}

	// Await the redirect off the request path: the client opens the URL, consents, and
	// polls List for the result.
	go func() {
		ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
		defer cancel()
		tokens, err := pa.Wait(ctx)
		if err != nil {
			fail(fmt.Errorf("connect %q: %w", provider, err))
			return
		}
		// Persist the refresh token AND the resolved client creds (dynamic-registration
		// creds must survive restarts to refresh without re-registering).
		if err := oauth.WriteToken(reg.p.TokenPath, pa.ClientID, pa.ClientSecret, tokens.Refresh); err != nil {
			fail(fmt.Errorf("connect %q: persist token: %w", provider, err))
			return
		}
		src, err := m.refreshSource(reg.p, pa.ClientID, pa.ClientSecret, tokens.Refresh)
		if err != nil {
			fail(fmt.Errorf("connect %q: build source: %w", provider, err))
			return
		}
		reg.src.Set(src)
		reg.mu.Lock()
		reg.connecting = false
		reg.lastErr = ""
		reg.mu.Unlock()
		log.Printf("silt: connect %q: connected", provider)
	}()
	return pa.AuthURL, nil
}

// Disconnect clears a provider's connection: it empties the live token source and
// removes the persisted token, so the provider reverts to "not connected" (its pulls
// then fail with a clear auth error until reconnected).
func (m *Manager) Disconnect(provider string) error {
	m.mu.RLock()
	reg, ok := m.providers[provider]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("connect: unknown provider %q", provider)
	}
	reg.src.Set(nil)
	reg.mu.Lock()
	reg.connecting, reg.lastErr = false, ""
	reg.mu.Unlock()
	if err := os.Remove(reg.p.TokenPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("connect: remove token for %q: %w", provider, err)
	}
	return nil
}

// refreshSource builds the ongoing RefreshSource for a provider. clientID/clientSecret
// are the resolved creds (static, or dynamically registered) — empty at boot, where
// oauth.New loads the persisted creds from TokenPath. seed is the just-minted refresh
// token, if any; when empty, New loads the persisted one.
func (m *Manager) refreshSource(p Provider, clientID, clientSecret, seed string) (oauth.TokenSource, error) {
	return oauth.New(oauth.Config{
		Client:       m.client,
		TokenURL:     p.TokenURL,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Auth:         p.Auth.Auth,
		SeedRefresh:  seed,
		TokenPath:    p.TokenPath,
	})
}
