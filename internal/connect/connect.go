// Package connect is the serve-layer OAuth connection manager: it drives the one-time
// "connect" (authorization-code flow) for each external provider, persists the minted
// refresh token, and hot-swaps a live RefreshSource into the connector's token seam so
// pulls start working without a restart (§10). Client credentials never touch
// project.yml — they are wired in at the composition root.
package connect

import (
	"context"
	"fmt"
	"log"
	"net/http"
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
// at boot from a persisted token or later by Connect.
type registered struct {
	p          Provider
	src        *oauth.SwapSource
	connecting sync.Mutex // held for the duration of one Connect (rejects concurrent connects)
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
		src, err := m.refreshSource(p, "")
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
		out = append(out, api.Connection{Provider: name, Connected: reg.src.Connected()})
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
	if !reg.connecting.TryLock() {
		return "", fmt.Errorf("connect: %q is already connecting", provider)
	}

	auth := reg.p.Auth
	auth.Client = m.client
	pa, err := auth.Begin()
	if err != nil {
		reg.connecting.Unlock()
		return "", fmt.Errorf("connect %q: %w", provider, err)
	}

	// Await the redirect off the request path: the client opens the URL, consents, and
	// polls List for the result. The lock is held until this finishes (or times out).
	go func() {
		defer reg.connecting.Unlock()
		ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
		defer cancel()
		tokens, err := pa.Wait(ctx)
		if err != nil {
			log.Printf("silt: connect %q: %v", provider, err)
			return
		}
		if err := oauth.WriteRefresh(reg.p.TokenPath, tokens.Refresh); err != nil {
			log.Printf("silt: connect %q: persist token: %v", provider, err)
			return
		}
		src, err := m.refreshSource(reg.p, tokens.Refresh)
		if err != nil {
			log.Printf("silt: connect %q: build source: %v", provider, err)
			return
		}
		reg.src.Set(src)
		log.Printf("silt: connect %q: connected", provider)
	}()
	return pa.AuthURL, nil
}

// refreshSource builds the ongoing RefreshSource for a provider (post-connect or from a
// persisted token). seed is the just-minted token, if any; when empty, New loads the
// persisted one.
func (m *Manager) refreshSource(p Provider, seed string) (oauth.TokenSource, error) {
	return oauth.New(oauth.Config{
		Client:       m.client,
		TokenURL:     p.TokenURL,
		ClientID:     p.Auth.ClientID,
		ClientSecret: p.Auth.ClientSecret,
		Auth:         p.Auth.Auth,
		SeedRefresh:  seed,
		TokenPath:    p.TokenPath,
	})
}
