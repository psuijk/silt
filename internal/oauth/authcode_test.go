package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// redirectingOpener plays the provider: it parses the authorize URL, then GETs the
// loopback redirect_uri with the given code + the real state, driving the callback. It
// runs synchronously (the callback handler sends to a buffered channel, so it won't
// block), and records the authorize URL so a test can inspect PKCE params.
func redirectingOpener(t *testing.T, code string, sawAuthURL *url.URL) func(string) error {
	t.Helper()
	return func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		*sawAuthURL = *u
		cb := u.Query().Get("redirect_uri") + "?code=" + code + "&state=" + u.Query().Get("state")
		resp, err := http.Get(cb)
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
}

func TestAuthorizeHappyPath(t *testing.T) {
	var gotVerifier string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if g := r.Form.Get("grant_type"); g != "authorization_code" {
			t.Errorf("grant_type = %q, want authorization_code", g)
		}
		if r.Form.Get("code") != "the-code" {
			t.Errorf("code = %q, want the-code", r.Form.Get("code"))
		}
		if r.Form.Get("redirect_uri") == "" {
			t.Error("exchange missing redirect_uri")
		}
		gotVerifier = r.Form.Get("code_verifier")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	}))
	defer ts.Close()

	cfg := AuthCodeConfig{
		AuthURL:    "http://auth.invalid/authorize",
		TokenURL:   ts.URL,
		ClientID:   "cid",
		Auth:       AuthPost,
		Scopes:     []string{"scope.a", "scope.b"},
		AuthParams: map[string]string{"access_type": "offline"},
	}
	var authURL url.URL
	tok, err := cfg.Authorize(context.Background(), redirectingOpener(t, "the-code", &authURL))
	if err != nil {
		t.Fatal(err)
	}
	if tok.Access != "at" || tok.Refresh != "rt" {
		t.Fatalf("tokens = %+v, want at/rt", tok)
	}
	if tok.Expiry.Before(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("expiry not ~1h out: %v", tok.Expiry)
	}

	// PKCE binding: the challenge in the authorize URL must be S256(verifier) that the
	// token endpoint received.
	wantChallenge := base64.RawURLEncoding.EncodeToString(hash(gotVerifier))
	if got := authURL.Query().Get("code_challenge"); got != wantChallenge {
		t.Fatalf("code_challenge = %q, want S256(verifier) = %q", got, wantChallenge)
	}
	if m := authURL.Query().Get("code_challenge_method"); m != "S256" {
		t.Fatalf("code_challenge_method = %q, want S256", m)
	}
	// Extra authorize params flow through.
	if authURL.Query().Get("access_type") != "offline" {
		t.Error("access_type=offline not forwarded to authorize URL")
	}
}

func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// With a Register hook (dynamic client registration), the minted client creds flow into
// both the authorize URL (client_id) and the token exchange (basic auth).
func TestAuthorizeUsesDynamicRegistration(t *testing.T) {
	var basic string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		basic = u + ":" + p
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	}))
	defer ts.Close()

	var gotRedirect string
	cfg := AuthCodeConfig{
		AuthURL:  "http://auth.invalid/authorize",
		TokenURL: ts.URL,
		Auth:     AuthBasic,
		Scopes:   []string{"meeting:read"},
		Register: func(_ context.Context, redirectURI string) (string, string, error) {
			gotRedirect = redirectURI // the exact loopback URI is handed to registration
			return "dyn-id", "dyn-secret", nil
		},
	}
	var authURL url.URL
	tok, err := cfg.Authorize(context.Background(), redirectingOpener(t, "the-code", &authURL))
	if err != nil {
		t.Fatal(err)
	}
	if tok.Refresh != "rt" {
		t.Fatalf("refresh = %q, want rt", tok.Refresh)
	}
	if authURL.Query().Get("client_id") != "dyn-id" {
		t.Fatalf("authorize client_id = %q, want the registered dyn-id", authURL.Query().Get("client_id"))
	}
	if basic != "dyn-id:dyn-secret" {
		t.Fatalf("exchange basic auth = %q, want dyn-id:dyn-secret", basic)
	}
	if gotRedirect == "" || !strings.HasPrefix(gotRedirect, "http://127.0.0.1:") {
		t.Fatalf("registration got redirect %q, want a loopback URI", gotRedirect)
	}
}

// A callback whose state doesn't match the one we issued is rejected (CSRF guard).
func TestAuthorizeStateMismatch(t *testing.T) {
	cfg := AuthCodeConfig{AuthURL: "http://auth.invalid/authorize", TokenURL: "http://token.invalid", ClientID: "cid"}
	open := func(raw string) error {
		u, _ := url.Parse(raw)
		cb := u.Query().Get("redirect_uri") + "?code=x&state=WRONG"
		resp, err := http.Get(cb)
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
	if _, err := cfg.Authorize(context.Background(), open); err == nil {
		t.Fatal("want error on state mismatch, got nil")
	}
}

// If the user never completes consent, a cancelled context ends the wait.
func TestAuthorizeContextCancel(t *testing.T) {
	cfg := AuthCodeConfig{AuthURL: "http://auth.invalid/authorize", TokenURL: "http://token.invalid", ClientID: "cid"}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	noop := func(string) error { return nil } // browser opens but no one redirects back
	if _, err := cfg.Authorize(ctx, noop); err == nil {
		t.Fatal("want context error when no callback arrives, got nil")
	}
}

// An exchange that yields no refresh token is an error — the connection couldn't persist.
func TestAuthorizeNoRefreshToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"at","expires_in":3600}`))
	}))
	defer ts.Close()
	cfg := AuthCodeConfig{AuthURL: "http://auth.invalid/authorize", TokenURL: ts.URL, ClientID: "cid", Auth: AuthPost}
	var authURL url.URL
	if _, err := cfg.Authorize(context.Background(), redirectingOpener(t, "c", &authURL)); err == nil {
		t.Fatal("want error when exchange returns no refresh_token, got nil")
	}
}
