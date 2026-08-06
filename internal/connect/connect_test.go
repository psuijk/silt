package connect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/oauth"
)

// tokenServer fakes a provider's token endpoint: the code exchange yields a refresh
// token; the later refresh grant yields a fresh access token.
func tokenServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			_, _ = w.Write([]byte(`{"access_token":"at1","refresh_token":"rt1","expires_in":3600}`))
		case "refresh_token":
			_, _ = w.Write([]byte(`{"access_token":"at2","expires_in":3600}`))
		default:
			http.Error(w, "bad grant", http.StatusBadRequest)
		}
	}))
}

// playRedirect simulates the browser: parse the consent URL and GET the loopback
// redirect_uri with a code + the issued state, driving the background waiter.
func playRedirect(t *testing.T, authURL, code string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	cb := u.Query().Get("redirect_uri") + "?code=" + code + "&state=" + u.Query().Get("state")
	resp, err := http.Get(cb)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// waitConnected polls until the source is connected (the background waiter swaps it in
// shortly after the redirect) or a short deadline elapses.
func waitConnected(src *oauth.SwapSource) bool {
	for i := 0; i < 200; i++ {
		if src.Connected() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func provider(name, tokenURL, tokenPath string) Provider {
	return Provider{
		Name: name,
		Auth: oauth.AuthCodeConfig{
			AuthURL:    "http://auth.invalid/authorize",
			TokenURL:   tokenURL,
			ClientID:   "cid",
			Auth:       oauth.AuthPost,
			Scopes:     []string{"scope.a"},
			AuthParams: map[string]string{"access_type": "offline"},
		},
		TokenURL:  tokenURL,
		TokenPath: tokenPath,
	}
}

// A full connect: Begin returns a consent URL; once the browser redirect is played, the
// background waiter exchanges + persists + swaps in a live source, and List flips to
// connected. The swapped source then yields a working token via the refresh grant.
func TestConnectEndToEnd(t *testing.T) {
	ts := tokenServer(t)
	defer ts.Close()
	path := filepath.Join(t.TempDir(), "gdoc.json")
	m := New(context.Background(), ts.Client(), 5*time.Second)

	src, err := m.Register(provider("gdoc", ts.URL, path))
	if err != nil {
		t.Fatal(err)
	}
	if src.Connected() {
		t.Fatal("provider connected before Begin")
	}

	authURL, err := m.Begin("gdoc")
	if err != nil {
		t.Fatal(err)
	}
	playRedirect(t, authURL, "the-code")

	if !waitConnected(src) {
		t.Fatal("not connected after the redirect")
	}
	if !oauth.HasRefresh(path) {
		t.Fatal("refresh token not persisted")
	}
	cons := m.List()
	if len(cons) != 1 || cons[0].Provider != "gdoc" || !cons[0].Connected {
		t.Fatalf("List = %+v, want gdoc connected", cons)
	}
	tok, err := src.Token(context.Background()) // exercises the refresh grant
	if err != nil {
		t.Fatal(err)
	}
	if tok != "at2" {
		t.Fatalf("token = %q, want at2 (from refresh grant)", tok)
	}
}

// A dynamic-registration provider (Read.ai style): connect registers a client, persists
// the minted client creds + refresh, and a fresh manager auto-connects from that file —
// refreshing with the persisted dynamic creds, no re-registration.
func TestConnectDynamicRegistration(t *testing.T) {
	ts := tokenServer(t)
	defer ts.Close()
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"dyn-cid","client_secret":"dyn-sec"}`))
	}))
	defer reg.Close()

	path := filepath.Join(t.TempDir(), "readai.json")
	p := Provider{
		Name: "readai",
		Auth: oauth.AuthCodeConfig{
			AuthURL:  "http://auth.invalid/authorize",
			TokenURL: ts.URL,
			Auth:     oauth.AuthBasic,
			Scopes:   []string{"meeting:read"},
			Register: oauth.DynamicRegister(ts.Client(), reg.URL, "silt", []string{"meeting:read"}),
		},
		TokenURL:  ts.URL,
		TokenPath: path,
	}

	m := New(context.Background(), ts.Client(), 5*time.Second)
	src, err := m.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	authURL, err := m.Begin("readai")
	if err != nil {
		t.Fatal(err)
	}
	playRedirect(t, authURL, "the-code")
	if !waitConnected(src) {
		t.Fatal("not connected after redirect")
	}

	// The persisted file carries the DYNAMIC client creds (needed to refresh later).
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "dyn-cid") || !strings.Contains(string(data), "dyn-sec") {
		t.Fatalf("persisted file missing dynamic client creds: %s", data)
	}

	// Boot: a fresh manager over the same path auto-connects and can refresh with the
	// persisted dynamic creds — no browser, no re-registration.
	m2 := New(context.Background(), ts.Client(), time.Second)
	src2, err := m2.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	if !src2.Connected() {
		t.Fatal("fresh manager did not auto-connect from persisted dynamic creds")
	}
	tok, err := src2.Token(context.Background()) // refresh grant with persisted creds
	if err != nil {
		t.Fatal(err)
	}
	if tok != "at2" {
		t.Fatalf("token = %q, want at2 (refresh with persisted dynamic creds)", tok)
	}
}

// A provider with a persisted token boots connected — no browser, no Begin.
func TestRegisterAutoConnectsFromPersisted(t *testing.T) {
	ts := tokenServer(t)
	defer ts.Close()
	path := filepath.Join(t.TempDir(), "gdoc.json")
	if err := oauth.WriteRefresh(path, "rt-existing"); err != nil {
		t.Fatal(err)
	}
	m := New(context.Background(), ts.Client(), time.Second)

	src, err := m.Register(provider("gdoc", ts.URL, path))
	if err != nil {
		t.Fatal(err)
	}
	if !src.Connected() {
		t.Fatal("provider with a persisted token should boot connected")
	}
}

// Beginning a connect for an unregistered provider errors.
func TestBeginUnknownProvider(t *testing.T) {
	m := New(context.Background(), nil, time.Second)
	if _, err := m.Begin("nope"); err == nil {
		t.Fatal("want error for unknown provider, got nil")
	}
}

// A duplicate registration is rejected.
func TestRegisterDuplicate(t *testing.T) {
	m := New(context.Background(), nil, time.Second)
	p := provider("gdoc", "http://token.invalid", filepath.Join(t.TempDir(), "g.json"))
	if _, err := m.Register(p); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Register(p); err == nil {
		t.Fatal("want error registering a duplicate provider, got nil")
	}
}
