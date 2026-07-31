package readai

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

// A valid access token is cached to its expiry: a second Token() makes no HTTP call.
func TestOAuthCachesAccessToken(t *testing.T) {
	var calls int
	c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"rt1"}`), nil
	})}
	ts, err := NewOAuthTokenSource(c, "cid", "csec", "rt0", "")
	if err != nil {
		t.Fatal(err)
	}

	a, err := ts.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := ts.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("HTTP calls = %d, want 1 (second must be cached)", calls)
	}
	if a != "at" || b != "at" {
		t.Fatalf("tokens = %q, %q; want both \"at\"", a, b)
	}
}

// Each refresh presents the refresh token from the PREVIOUS grant (rotation), and
// the grant is a proper basic-auth refresh_token POST. expires_in:0 forces every
// Token() to refresh, so we can observe the rotation across two calls.
func TestOAuthRotatesRefreshToken(t *testing.T) {
	var sent []string
	var n int
	c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if id, _, ok := r.BasicAuth(); !ok || id != "cid" {
			t.Errorf("missing/wrong basic auth: id=%q ok=%v", id, ok)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if g := r.FormValue("grant_type"); g != "refresh_token" {
			t.Errorf("grant_type = %q, want refresh_token", g)
		}
		sent = append(sent, r.FormValue("refresh_token"))
		n++
		return okJSON(fmt.Sprintf(`{"access_token":"at%d","expires_in":0,"refresh_token":"rt%d"}`, n, n)), nil
	})}
	ts, err := NewOAuthTokenSource(c, "cid", "csec", "rt0", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := ts.Token(context.Background()); err != nil { // presents rt0, receives rt1
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err != nil { // must present rt1, receives rt2
		t.Fatal(err)
	}
	if len(sent) != 2 || sent[0] != "rt0" || sent[1] != "rt1" {
		t.Fatalf("refresh tokens presented = %v, want [rt0 rt1] (rotation adopted)", sent)
	}
}

// A non-200 from the token endpoint surfaces as an error (no token returned).
func TestOAuthErrorsOnNon200(t *testing.T) {
	c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Status: "401 Unauthorized", Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`)), Header: make(http.Header)}, nil
	})}
	ts, err := NewOAuthTokenSource(c, "cid", "csec", "rt0", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err == nil {
		t.Fatal("want error on 401 from token endpoint, got nil")
	}
}

// A rotated refresh token is persisted to disk (so a restart survives).
func TestOAuthPersistsRotatedRefreshToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "readai-refresh.json")
	c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"rotated"}`), nil
	})}
	ts, err := NewOAuthTokenSource(c, "cid", "csec", "seed", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err != nil {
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

// On construct, a persisted token wins over the env seed — so restarts use the
// durable (latest) token, not a stale seed.
func TestOAuthLoadsPersistedRefreshOverSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "readai-refresh.json")
	if err := os.WriteFile(path, []byte(`{"refresh_token":"fromfile"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var presented string
	c := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		presented = r.FormValue("refresh_token")
		return okJSON(`{"access_token":"at","expires_in":599,"refresh_token":"next"}`), nil
	})}
	ts, err := NewOAuthTokenSource(c, "cid", "csec", "seed-should-be-ignored", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if presented != "fromfile" {
		t.Fatalf("presented refresh = %q, want fromfile (persisted must win over seed)", presented)
	}
}
