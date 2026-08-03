package gdoc

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/oauth"
	"gopkg.in/yaml.v3"
)

// block builds the mapping node the engine hands ParseConfig as SourceConfig.RawConfig
// (the value of a source's `config:` key). An empty string mimics an absent block.
func block(t *testing.T, s string) yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatalf("unmarshal test yaml: %v", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return yaml.Node{}
	}
	return *doc.Content[0]
}

func TestParseConfigDecodesDocID(t *testing.T) {
	got, err := Connector{}.ParseConfig(block(t, "doc_id: 1AbCxyz\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg := got.(config); cfg.DocID != "1AbCxyz" {
		t.Fatalf("doc_id = %q, want 1AbCxyz", cfg.DocID)
	}
}

// doc_id is required — an absent block is an error.
func TestParseConfigRequiresDocID(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(yaml.Node{}); err == nil {
		t.Fatal("want error for missing doc_id, got nil")
	}
}

// A misspelled key must error, not be silently ignored.
func TestParseConfigRejectsUnknownKey(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "docid: x\n")); err == nil {
		t.Fatal("want error for unknown key, got nil")
	}
}

// A non-scalar doc_id is a type mismatch and must error.
func TestParseConfigRejectsNonScalarDocID(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "doc_id: {a: b}\n")); err == nil {
		t.Fatal("want error for non-scalar doc_id, got nil")
	}
}

// --- Pull ------------------------------------------------------------------

// roundTripFunc adapts a function to http.RoundTripper so tests hand the client canned
// responses without a live server. The fake receives the real *http.Request, so tests
// also assert the URL/query built.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func resp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// fakeCursor is the engine-persisted opaque cursor (§4.3), tracking Set/Changed.
type fakeCursor struct {
	val     string
	changed bool
}

func (c *fakeCursor) Get() string { return c.val }
func (c *fakeCursor) Set(s string) {
	if s != c.val {
		c.val, c.changed = s, true
	}
}
func (c *fakeCursor) Changed() bool { return c.changed }

// noExisting is the read-only index view; gdoc ignores it (detection is the cursor).
type noExisting struct{}

func (noExisting) Latest() (t time.Time, ok bool) { return }
func (noExisting) HasHash(string) bool            { return false }
func (noExisting) Has(string) bool                { return false }

// testConn builds a Connector served by fn, with a fixed Bearer.
func testConn(fn func(*http.Request) (*http.Response, error)) Connector {
	return New(&http.Client{Transport: roundTripFunc(fn)}, oauth.StaticToken("ya29.x"))
}

func srcCfg(docID string) api.SourceConfig {
	return api.SourceConfig{Key: "spec", Type: sourceType, FetchParams: config{DocID: docID}}
}

// A fresh cursor (no prior version) → export the doc, emit one RawContent, and stage
// the new version so the engine persists it.
func TestPullFreshExportsAndSetsCursor(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/export"):
			return resp(200, "# Spec\n\nhello"), nil
		default: // files.get
			return resp(200, `{"version":"42","name":"Spec","modifiedTime":"2026-07-30T12:00:00Z","mimeType":"application/vnd.google-apps.document"}`), nil
		}
	})
	cur := &fakeCursor{}
	got, err := c.Pull(context.Background(), srcCfg("doc123"), noExisting{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d RawContent, want 1", len(got))
	}
	rc := got[0]
	if rc.SourceID != "doc123" || rc.Ext != "md" || rc.MIME != exportMIME {
		t.Fatalf("bad RawContent identity: %+v", rc)
	}
	if string(rc.Bytes) != "# Spec\n\nhello" {
		t.Fatalf("body = %q", rc.Bytes)
	}
	if rc.Title != "Spec" {
		t.Fatalf("title = %q, want Spec", rc.Title)
	}
	if rc.OccurredAt == nil || !rc.OccurredAt.Equal(time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("occurredAt = %v", rc.OccurredAt)
	}
	if cur.Get() != "42" || !cur.Changed() {
		t.Fatalf("cursor = %q changed=%v, want 42/true", cur.Get(), cur.Changed())
	}
}

// Unchanged version (cursor already holds it) → nothing new, no export call, cursor
// untouched.
func TestPullUnchangedVersionNoop(t *testing.T) {
	var exported bool
	c := testConn(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/export") {
			exported = true
		}
		return resp(200, `{"version":"42","name":"Spec","modifiedTime":"2026-07-30T12:00:00Z","mimeType":"application/vnd.google-apps.document"}`), nil
	})
	cur := &fakeCursor{val: "42"}
	got, err := c.Pull(context.Background(), srcCfg("doc123"), noExisting{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d RawContent, want 0", len(got))
	}
	if exported {
		t.Fatal("exported an unchanged doc")
	}
	if cur.Changed() {
		t.Fatal("cursor changed on a no-op")
	}
}

// Pointing gdoc at a non-Doc (e.g. a Sheet) errors clearly and does not export.
func TestPullRejectsNonDoc(t *testing.T) {
	var exported bool
	c := testConn(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/export") {
			exported = true
		}
		return resp(200, `{"version":"7","name":"Budget","mimeType":"application/vnd.google-apps.spreadsheet"}`), nil
	})
	if _, err := c.Pull(context.Background(), srcCfg("sheet1"), noExisting{}, &fakeCursor{}); err == nil {
		t.Fatal("want error for a non-Doc file, got nil")
	}
	if exported {
		t.Fatal("exported a non-Doc file")
	}
}

// A metadata fetch error fails the source (and never reaches export).
func TestPullMetaErrorFailsSource(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return resp(404, `{"error":{"message":"File not found"}}`), nil
	})
	if _, err := c.Pull(context.Background(), srcCfg("missing"), noExisting{}, &fakeCursor{}); err == nil {
		t.Fatal("want error on 404 metadata, got nil")
	}
}
