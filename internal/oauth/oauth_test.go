package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// roundTripFunc + okJSON: the idiomatic Go HTTP fake — canned responses, no server,
// and the fake sees the real *http.Request so tests can assert what was sent.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okJSON(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func newSource(t *testing.T, fn roundTripFunc, cfg Config) *RefreshSource {
	t.Helper()
	cfg.Client = &http.Client{Transport: fn}
	if cfg.TokenURL == "" {
		cfg.TokenURL = "https://tok.example/oauth/token"
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStaticTokenReturnsBearer(t *testing.T) {
	tok, err := StaticToken("ory_at_abc").Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "ory_at_abc" {
		t.Fatalf("token = %q, want ory_at_abc", tok)
	}
}

// A valid access token is cached to its expiry: a second Token() makes no HTTP call.
func TestRefreshCachesAccessToken(t *testing.T) {
	var calls int
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"rt1"}`), nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "rt0"})

	a, _ := s.Token(context.Background())
	b, _ := s.Token(context.Background())
	if calls != 1 {
		t.Fatalf("HTTP calls = %d, want 1 (second cached)", calls)
	}
	if a != "at" || b != "at" {
		t.Fatalf("tokens = %q, %q; want both \"at\"", a, b)
	}
}

// AuthBasic (default): each grant presents the previous grant's rotated refresh token
// and authenticates via HTTP basic. expires_in:0 forces every call to refresh.
func TestRefreshRotatesAndUsesBasicAuth(t *testing.T) {
	var sent []string
	var n int
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		if id, _, ok := r.BasicAuth(); !ok || id != "cid" {
			t.Errorf("missing/wrong basic auth: id=%q ok=%v", id, ok)
		}
		_ = r.ParseForm()
		if r.FormValue("client_id") != "" {
			t.Errorf("basic auth must not also put client_id in the body")
		}
		sent = append(sent, r.FormValue("refresh_token"))
		n++
		return okJSON(fmt.Sprintf(`{"access_token":"at%d","expires_in":0,"refresh_token":"rt%d"}`, n, n)), nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "rt0", Auth: AuthBasic})

	s.Token(context.Background()) // presents rt0 → rt1
	s.Token(context.Background()) // must present rt1 → rt2
	if len(sent) != 2 || sent[0] != "rt0" || sent[1] != "rt1" {
		t.Fatalf("refresh tokens presented = %v, want [rt0 rt1]", sent)
	}
}

// AuthPost (Google): credentials go in the form body, not a basic-auth header.
func TestRefreshAuthPostPutsCredsInBody(t *testing.T) {
	var gotID, gotSecret string
	var hadBasic bool
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		_, _, hadBasic = r.BasicAuth()
		_ = r.ParseForm()
		gotID, gotSecret = r.FormValue("client_id"), r.FormValue("client_secret")
		return okJSON(`{"access_token":"at","expires_in":599}`), nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "rt0", Auth: AuthPost})

	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotID != "cid" || gotSecret != "csec" {
		t.Fatalf("body creds = %q/%q, want cid/csec", gotID, gotSecret)
	}
	if hadBasic {
		t.Fatal("AuthPost must not send a basic-auth header")
	}
}

func TestRefreshErrorsOnNon200(t *testing.T) {
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Status: "401 Unauthorized", Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`)), Header: make(http.Header)}, nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "rt0"})
	if _, err := s.Token(context.Background()); err == nil {
		t.Fatal("want error on 401 from token endpoint")
	}
}

// A rotated refresh token is persisted (so a restart survives).
func TestRefreshPersistsRotatedToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refresh.json")
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"rotated"}`), nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "seed", TokenPath: path})

	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file not written: %v", err)
	}
	var p persistedToken
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	if p.RefreshToken != "rotated" {
		t.Fatalf("persisted refresh = %q, want rotated", p.RefreshToken)
	}
}

// A persisted token wins over the env seed on construct.
func TestRefreshLoadsPersistedOverSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refresh.json")
	if err := os.WriteFile(path, []byte(`{"refresh_token":"fromfile"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var presented string
	s := newSource(t, func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		presented = r.FormValue("refresh_token")
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"next"}`), nil
	}, Config{ClientID: "cid", ClientSecret: "csec", SeedRefresh: "seed-should-be-ignored", TokenPath: path})

	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if presented != "fromfile" {
		t.Fatalf("presented refresh = %q, want fromfile", presented)
	}
}
