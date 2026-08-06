package oauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Tokens is the result of a completed authorization-code exchange — the one-time
// "connect" that yields the durable Refresh token a RefreshSource then keeps alive.
type Tokens struct {
	Access  string
	Refresh string
	Expiry  time.Time
}

// AuthCodeConfig describes a provider's authorization-code + PKCE flow: the initial
// consent that mints a refresh token. Auth selects how client creds reach the token
// exchange (basic vs post), matching Config so a provider uses the same method for both
// the initial exchange and later refreshes.
type AuthCodeConfig struct {
	Client       *http.Client // nil → http.DefaultClient
	AuthURL      string       // authorization endpoint (where the browser goes)
	TokenURL     string       // token endpoint (code → tokens)
	ClientID     string
	ClientSecret string
	Auth         AuthMethod
	Scopes       []string
	// AuthParams are extra authorize-URL params. Google needs access_type=offline and
	// prompt=consent to return a refresh token at all; Read.ai needs none.
	AuthParams map[string]string
	// Register, if set, obtains client credentials dynamically during Begin — RFC 7591
	// dynamic client registration (e.g. Read.ai), instead of a pre-registered
	// ClientID/ClientSecret. It receives the exact loopback redirect URI (servers like
	// Ory pin redirect_uris) and returns the client id/secret to use for this flow.
	Register func(ctx context.Context, redirectURI string) (clientID, clientSecret string, err error)
}

// authResult is the callback outcome carried from the loopback handler to Wait.
type authResult struct {
	code string
	err  error
}

// PendingAuth is an authorization-code + PKCE flow that has STARTED — loopback listener
// bound, consent URL ready — but not yet completed. Splitting "begin" from "wait" lets
// whoever should own the browser open AuthURL (here: the desktop client, so consent
// lands in the user's real browser — which is also required, since Google rejects OAuth
// in embedded webviews). The caller opens AuthURL, then calls Wait.
type PendingAuth struct {
	AuthURL string // the consent URL to open in a browser
	// The client credentials this flow resolved to — the static ones, or those minted by
	// a dynamic Register. The caller persists them so a restart can refresh.
	ClientID     string
	ClientSecret string

	cfg      AuthCodeConfig
	redirect string
	verifier string
	state    string
	srv      *http.Server
	done     chan authResult
}

// Begin starts the flow: bind a loopback listener (OS-chosen port), build the PKCE
// consent URL, and serve the redirect endpoint. The caller MUST call Wait or Close to
// release the listener.
//
// PKCE (code_challenge/verifier) secures the flow even though a desktop client's secret
// isn't confidential: an intercepted code is useless without the verifier, which never
// leaves this process.
func (cfg AuthCodeConfig) Begin(ctx context.Context) (*PendingAuth, error) {
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // :0 → the OS picks a free port
	if err != nil {
		return nil, fmt.Errorf("oauth: loopback listen: %w", err)
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	// Dynamic client registration (if any) runs now — it needs the exact redirect URI.
	if cfg.Register != nil {
		id, secret, err := cfg.Register(ctx, redirect)
		if err != nil {
			ln.Close()
			return nil, fmt.Errorf("oauth: dynamic client registration: %w", err)
		}
		cfg.ClientID, cfg.ClientSecret = id, secret
	}

	verifier, err := randB64(32)
	if err != nil {
		ln.Close()
		return nil, err
	}
	state, err := randB64(16)
	if err != nil {
		ln.Close()
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", redirect)
	q.Set("scope", strings.Join(cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	for k, v := range cfg.AuthParams {
		q.Set(k, v)
	}

	pa := &PendingAuth{
		AuthURL:      cfg.AuthURL + "?" + q.Encode(),
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		cfg:          cfg,
		redirect:     redirect,
		verifier:     verifier,
		state:        state,
		done:         make(chan authResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", pa.handleCallback)
	pa.srv = &http.Server{Handler: mux}
	go pa.srv.Serve(ln)
	return pa, nil
}

// handleCallback receives the provider's redirect (one request carries the code).
func (pa *PendingAuth) handleCallback(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	var res authResult
	switch {
	case qp.Get("state") != pa.state: // CSRF guard
		res.err = fmt.Errorf("oauth: callback state mismatch")
	case qp.Get("error") != "":
		msg := qp.Get("error")
		if d := qp.Get("error_description"); d != "" {
			msg += ": " + d
		}
		res.err = fmt.Errorf("oauth: authorization denied: %s", msg)
	case qp.Get("code") == "":
		res.err = fmt.Errorf("oauth: callback missing code")
	default:
		res.code = qp.Get("code")
	}
	if res.err != nil {
		w.WriteHeader(http.StatusBadRequest)
		// Show the actual reason in the tab so a failure is diagnosable at a glance.
		fmt.Fprintf(w, "silt: authorization failed\n\n%s\n\nYou can close this tab.", res.err)
	} else {
		io.WriteString(w, "silt: connected — you can close this tab and return to the app.")
	}
	select {
	case pa.done <- res: // buffered(1): first callback wins, extras dropped
	default:
	}
}

// Wait blocks until the browser redirects back (or ctx elapses), then exchanges the
// code for tokens. It always releases the loopback listener.
func (pa *PendingAuth) Wait(ctx context.Context) (Tokens, error) {
	defer pa.srv.Close()
	select {
	case <-ctx.Done(): // user never finished (timeout/cancel)
		return Tokens{}, ctx.Err()
	case res := <-pa.done:
		if res.err != nil {
			return Tokens{}, res.err
		}
		return pa.cfg.exchange(ctx, res.code, pa.verifier, pa.redirect)
	}
}

// Close releases the loopback listener without waiting (abandon path).
func (pa *PendingAuth) Close() {
	if pa.srv != nil {
		pa.srv.Close()
	}
}

// Authorize is begin + open + wait in one call — used where the SAME process opens the
// browser (e.g. tests). Production splits these so the client opens the browser.
func (cfg AuthCodeConfig) Authorize(ctx context.Context, open func(url string) error) (Tokens, error) {
	pa, err := cfg.Begin(ctx)
	if err != nil {
		return Tokens{}, err
	}
	if err := open(pa.AuthURL); err != nil {
		pa.Close()
		return Tokens{}, fmt.Errorf("oauth: open browser: %w", err)
	}
	return pa.Wait(ctx)
}

// exchange trades the authorization code (+ PKCE verifier) for tokens. redirect_uri must
// match the one sent to the authorize endpoint, or providers reject the exchange.
func (cfg AuthCodeConfig) exchange(ctx context.Context, code, verifier, redirect string) (Tokens, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirect)
	form.Set("code_verifier", verifier)
	if cfg.Auth == AuthPost { // client_secret_post: creds in the body
		form.Set("client_id", cfg.ClientID)
		form.Set("client_secret", cfg.ClientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, fmt.Errorf("oauth: build exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cfg.Auth == AuthBasic { // client_secret_basic: Authorization header
		req.SetBasicAuth(cfg.ClientID, cfg.ClientSecret)
	}

	resp, err := cfg.Client.Do(req)
	if err != nil {
		return Tokens{}, fmt.Errorf("oauth: exchange request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Tokens{}, fmt.Errorf("oauth: exchange: %s: %s", resp.Status, bytes.TrimSpace(body))
	}
	var tr tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return Tokens{}, fmt.Errorf("oauth: exchange decode: %w", err)
	}
	if tr.RefreshToken == "" {
		// Without a refresh token the connection can't survive the access token's ~1h
		// life — usually a missing offline-access / consent-prompt param (see AuthParams).
		return Tokens{}, fmt.Errorf("oauth: exchange returned no refresh_token")
	}
	return Tokens{
		Access:  tr.AccessToken,
		Refresh: tr.RefreshToken,
		Expiry:  time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
	}, nil
}

// OpenBrowser opens u in the user's default browser — the production open() for
// Authorize. Best-effort per OS; Start (not Run) so it doesn't block on the browser.
func OpenBrowser(u string) error {
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler"}
	default: // linux, *bsd
		cmd = "xdg-open"
	}
	return exec.Command(cmd, append(args, u)...).Start()
}

// DynamicRegister builds a Register hook that performs RFC 7591 dynamic client
// registration at registerURL — requesting client_secret_basic plus the authorization-
// code + refresh-token grants for the given scopes — and returns the issued client
// credentials. It registers the exact loopback redirect URI it is handed (Ory and
// friends pin redirect_uris, so registration must happen after the port is bound).
func DynamicRegister(client *http.Client, registerURL, clientName string, scopes []string) func(context.Context, string) (string, string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	return func(ctx context.Context, redirectURI string) (string, string, error) {
		body, err := json.Marshal(map[string]any{
			"client_name":                clientName,
			"redirect_uris":              []string{redirectURI},
			"grant_types":                []string{"authorization_code", "refresh_token"},
			"response_types":             []string{"code"},
			"token_endpoint_auth_method": "client_secret_basic",
			"scope":                      strings.Join(scopes, " "),
		})
		if err != nil {
			return "", "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, registerURL, bytes.NewReader(body))
		if err != nil {
			return "", "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return "", "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return "", "", fmt.Errorf("register %s: %s: %s", registerURL, resp.Status, bytes.TrimSpace(snippet))
		}
		var out struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return "", "", fmt.Errorf("register decode: %w", err)
		}
		if out.ClientID == "" {
			return "", "", fmt.Errorf("register: response had no client_id")
		}
		return out.ClientID, out.ClientSecret, nil
	}
}

// randB64 returns n cryptographically-random bytes as unpadded base64url — used for the
// PKCE verifier and the state nonce.
func randB64(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("oauth: rand: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
