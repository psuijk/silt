package readai

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/oauth"
	"gopkg.in/yaml.v3"
)

// block builds the mapping node the engine hands ParseConfig as SourceConfig.RawConfig
// — i.e. the value of a source's `config:` key. Unmarshalling into a Node yields a
// document wrapper; the engine passes the inner mapping, so unwrap it. An empty
// string mimics an absent `config:` block (a zero Node).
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

func TestParseConfigDecodesFolder(t *testing.T) {
	got, err := Connector{}.ParseConfig(block(t, "folder: ACME calls\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg := got.(config); cfg.Folder != "ACME calls" {
		t.Fatalf("folder = %q, want %q", cfg.Folder, "ACME calls")
	}
}

// A `since` date decodes into time.Time (YAML native timestamp).
func TestParseConfigDecodesSince(t *testing.T) {
	got, err := Connector{}.ParseConfig(block(t, "folder: axiom\nsince: 2026-07-16\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := got.(config)
	if cfg.Folder != "axiom" {
		t.Fatalf("folder = %q, want axiom", cfg.Folder)
	}
	if want := time.Date(2026, 7, 16, 0, 0, 0, 0, time.UTC); !cfg.Since.Equal(want) {
		t.Fatalf("since = %v, want %v", cfg.Since, want)
	}
}

// The UI sends `since` as a quoted date string (a YAML !!str, not a timestamp) — it must
// still parse. This is the case that used to fail with a time-parse error.
func TestParseConfigDecodesSinceString(t *testing.T) {
	got, err := Connector{}.ParseConfig(block(t, "folder: Banks\nsince: \"2026-08-01\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC); !got.(config).Since.Equal(want) {
		t.Fatalf("since = %v, want %v", got.(config).Since, want)
	}
}

// A malformed `since` is a clear error, not a silent zero.
func TestParseConfigRejectsBadSince(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "since: last-tuesday\n")); err == nil {
		t.Fatal("want error for an unparseable since, got nil")
	}
}

// An absent block is valid and means "no folder scope" (pull the whole account).
func TestParseConfigAbsentBlockMeansAll(t *testing.T) {
	got, err := Connector{}.ParseConfig(yaml.Node{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := got.(config); cfg.Folder != "" {
		t.Fatalf("folder = %q, want empty (pull all)", cfg.Folder)
	}
}

// A misspelled key must error, not silently decode to empty (which would wrongly
// mean "pull all"). This is the whole point of strict decoding.
func TestParseConfigRejectsUnknownKey(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "foldr: ACME\n")); err == nil {
		t.Fatal("want error for unknown key, got nil")
	}
}

// A non-scalar folder is a type mismatch and must error.
func TestParseConfigRejectsNonScalarFolder(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "folder: {a: b}\n")); err == nil {
		t.Fatal("want error for non-scalar folder, got nil")
	}
}

// --- Pull ------------------------------------------------------------------

// testNow is the fixed "now" for window-boundary tests (injected via c.now).
var testNow = time.Date(2026, 7, 31, 0, 0, 0, 0, time.UTC)

// roundTripFunc adapts a function to http.RoundTripper so tests hand the client
// canned responses without a live server — the idiomatic Go HTTP fake. The fake
// receives the real *http.Request, so tests also assert the URL/query/headers built.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okJSON(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// testConn builds a Connector served by fn, with a fixed Bearer and the fixed clock.
func testConn(fn func(*http.Request) (*http.Response, error)) Connector {
	c := New(&http.Client{Transport: roundTripFunc(fn)}, oauth.StaticToken("ory_at_x"))
	c.now = func() time.Time { return testNow }
	return c
}

// srcCfg is a resolved readai SourceConfig scoped to folder (empty = whole account).
func srcCfg(folder string) api.SourceConfig {
	return api.SourceConfig{Key: "acme-calls", Type: sourceType, FetchParams: config{Folder: folder}}
}

// existingLatest is a canned Existing whose Latest() live mode reads.
type existingLatest struct {
	t  time.Time
	ok bool
}

func (e existingLatest) Latest() (time.Time, bool) { return e.t, e.ok }
func (existingLatest) HasHash(string) bool         { return false }
func (existingLatest) Has(string) bool             { return false }

// fakeCursor is the engine-persisted opaque cursor (0019 backfill state).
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

// countingToken records how many times Token is called (to prove per-page fetch).
type countingToken struct{ n int }

func (t *countingToken) Token(context.Context) (string, error) { t.n++; return "tok", nil }

// The Bearer is fetched once PER PAGE, not once for the whole scan — so a long
// paginated pull can refresh a token that expires mid-scan.
func TestPullFetchesTokenPerPage(t *testing.T) {
	tok := &countingToken{}
	var calls int
	c := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return okJSON(`{"has_more":true,"data":[{"id":"m1","start_time_ms":1,"end_time_ms":2,"title":"a","transcript":{"text":"A"}}]}`), nil
		}
		return okJSON(`{"has_more":false,"data":[{"id":"m2","start_time_ms":3,"end_time_ms":4,"title":"b","transcript":{"text":"B"}}]}`), nil
	})}, tok)

	// live cursor so it runs a single steady-state fetch that paginates twice.
	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	if tok.n != 2 {
		t.Fatalf("Token called %d times, want 2 (once per page)", tok.n)
	}
}

// Field mapping (meeting -> RawContent), exercised in live mode with an epoch floor.
func TestPullMapsMeeting(t *testing.T) {
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[
			{"id":"m1","start_time_ms":1733800000000,"end_time_ms":1733803600000,"title":"Weekly sync","platform":"zoom","folders":["ACME"],"transcript":{"text":"[Alice]: hi"}}
		]}`), nil
	})

	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	it := items[0]
	if it.SourceID != "m1" || it.Title != "Weekly sync" || it.Ext != "txt" || string(it.Bytes) != "[Alice]: hi" {
		t.Fatalf("bad mapping: %+v", it)
	}
	if it.OccurredAt == nil || !it.OccurredAt.Equal(time.UnixMilli(1733800000000).UTC()) {
		t.Fatalf("OccurredAt = %v", it.OccurredAt)
	}
	if got := gotReq.Header.Get("Authorization"); got != "Bearer ory_at_x" {
		t.Fatalf("auth header = %q", got)
	}
	q := gotReq.URL.Query()
	if q.Get("limit") != "10" || q.Get("expand[]") != "transcript" {
		t.Fatalf("query = %v; want limit=10 & expand[]=transcript", q)
	}
}

// Fresh + no `since`: go straight to live floored at now (no history), and record
// that in the cursor. Query is `.gt now` (which excludes all past meetings).
func TestPullFreshNoSinceGoesLiveAtNow(t *testing.T) {
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cur := &fakeCursor{}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	if cur.val != liveCursor(testNow) {
		t.Fatalf("cursor = %q, want %q (live floored at now)", cur.val, liveCursor(testNow))
	}
	q := gotReq.URL.Query()
	if got := q.Get("start_time_ms.gt"); got != strconv.FormatInt(testNow.UnixMilli(), 10) {
		t.Fatalf(".gt = %q, want now=%d", got, testNow.UnixMilli())
	}
	if q.Has("start_time_ms.gte") || q.Has("start_time_ms.lt") {
		t.Fatalf("live must not send a window; got gte=%q lt=%q", q.Get("start_time_ms.gte"), q.Get("start_time_ms.lt"))
	}
}

// Fresh + `since` in the past: begin backfill — one window [since, since+Δ) and the
// cursor advances to the next window.
func TestPullFreshSinceStartsBackfill(t *testing.T) {
	since := testNow.AddDate(0, 0, -90)
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: config{Since: since}}
	cur := &fakeCursor{}
	if _, err := c.Pull(context.Background(), cfg, existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	q := gotReq.URL.Query()
	if q.Get("start_time_ms.gte") != strconv.FormatInt(since.UnixMilli(), 10) {
		t.Fatalf("gte = %q, want since=%d", q.Get("start_time_ms.gte"), since.UnixMilli())
	}
	end := since.Add(backfillWindow)
	if q.Get("start_time_ms.lt") != strconv.FormatInt(end.UnixMilli(), 10) {
		t.Fatalf("lt = %q, want since+Δ=%d", q.Get("start_time_ms.lt"), end.UnixMilli())
	}
	if cur.val != backfillCursor(end) {
		t.Fatalf("cursor = %q, want %q (next window)", cur.val, backfillCursor(end))
	}
}

// A backfill cursor mid-history advances by exactly one window.
func TestPullBackfillAdvancesWindow(t *testing.T) {
	start := testNow.AddDate(0, 0, -90)
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cur := &fakeCursor{val: backfillCursor(start)}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	if want := backfillCursor(start.Add(backfillWindow)); cur.val != want {
		t.Fatalf("cursor = %q, want %q", cur.val, want)
	}
}

// When a window reaches the present, backfill flips to live (floored at now).
func TestPullBackfillCatchUpFlipsToLive(t *testing.T) {
	start := testNow.AddDate(0, 0, -10) // start+Δ (30d) > now → caught up
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cur := &fakeCursor{val: backfillCursor(start)}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	if cur.val != liveCursor(testNow) {
		t.Fatalf("cursor = %q, want %q (flip to live)", cur.val, liveCursor(testNow))
	}
}

// Live mode is index-derived: gt = Latest when it's newer than the floor.
func TestPullLiveUsesLatestOverFloor(t *testing.T) {
	floor := testNow.AddDate(0, 0, -100)
	latest := testNow.AddDate(0, 0, -5)
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cur := &fakeCursor{val: liveCursor(floor)}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{t: latest, ok: true}, cur); err != nil {
		t.Fatal(err)
	}
	if got := gotReq.URL.Query().Get("start_time_ms.gt"); got != strconv.FormatInt(latest.UnixMilli(), 10) {
		t.Fatalf(".gt = %q, want Latest=%d", got, latest.UnixMilli())
	}
	if cur.changed {
		t.Fatal("live mode must not change the cursor")
	}
}

// Live mode with an empty index falls back to the floor (never an unbounded scan).
func TestPullLiveFloorWhenNoIndex(t *testing.T) {
	floor := testNow.AddDate(0, 0, -100)
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cur := &fakeCursor{val: liveCursor(floor)}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err != nil {
		t.Fatal(err)
	}
	if got := gotReq.URL.Query().Get("start_time_ms.gt"); got != strconv.FormatInt(floor.UnixMilli(), 10) {
		t.Fatalf(".gt = %q, want floor=%d", got, floor.UnixMilli())
	}
}

// has_more drives PAGE pagination within one query: page 2's page-cursor is the last
// id of page 1, and items from all pages are returned.
func TestPullPaginatesByCursor(t *testing.T) {
	var calls int
	var page2Cursor string
	c := testConn(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return okJSON(`{"has_more":true,"data":[
				{"id":"m1","start_time_ms":1,"end_time_ms":2,"title":"a","transcript":{"text":"A"}},
				{"id":"m2","start_time_ms":3,"end_time_ms":4,"title":"b","transcript":{"text":"B"}}
			]}`), nil
		}
		page2Cursor = r.URL.Query().Get("cursor")
		return okJSON(`{"has_more":false,"data":[
			{"id":"m3","start_time_ms":5,"end_time_ms":6,"title":"c","transcript":{"text":"C"}}
		]}`), nil
	})

	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || page2Cursor != "m2" || len(items) != 3 {
		t.Fatalf("calls=%d page2cursor=%q items=%d; want 2, m2, 3", calls, page2Cursor, len(items))
	}
}

// A configured folder keeps only meetings whose folders contain it.
func TestPullFiltersByFolder(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"has_more":false,"data":[
			{"id":"in","start_time_ms":1,"end_time_ms":2,"title":"keep","folders":["ACME","X"],"transcript":{"text":"K"}},
			{"id":"out","start_time_ms":3,"end_time_ms":4,"title":"drop","folders":["Other"],"transcript":{"text":"D"}}
		]}`), nil
	})
	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	items, err := c.Pull(context.Background(), srcCfg("ACME"), existingLatest{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].SourceID != "in" {
		t.Fatalf("folder filter: got %+v, want only id=in", items)
	}
}

// Active meetings (end_time_ms null) and empty-transcript meetings are dropped.
func TestPullSkipsActiveAndEmptyTranscript(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return okJSON(`{"has_more":false,"data":[
			{"id":"active","start_time_ms":1,"end_time_ms":null,"title":"live","transcript":{"text":"partial"}},
			{"id":"empty","start_time_ms":3,"end_time_ms":4,"title":"noscript","transcript":{"text":""}},
			{"id":"good","start_time_ms":5,"end_time_ms":6,"title":"done","transcript":{"text":"G"}}
		]}`), nil
	})
	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].SourceID != "good" {
		t.Fatalf("got %+v, want only id=good", items)
	}
}

// A non-200 response fails the pull.
func TestPullErrorsOnNon200(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Status: "429 Too Many Requests", Body: io.NopCloser(strings.NewReader("rate limited")), Header: make(http.Header)}, nil
	})
	cur := &fakeCursor{val: liveCursor(time.UnixMilli(0))}
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, cur); err == nil {
		t.Fatal("want error on 429, got nil")
	}
}

// Fetch params of an unexpected type is a wiring bug and must error, not panic.
func TestPullRejectsWrongFetchParams(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) { return okJSON(`{}`), nil })
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: "not-a-config"}
	if _, err := c.Pull(context.Background(), cfg, existingLatest{}, &fakeCursor{}); err == nil {
		t.Fatal("want error for wrong FetchParams type")
	}
}
