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
	"gopkg.in/yaml.v3"
)

// StaticToken hands back its fixed string as the Bearer, unchanged.
func TestStaticTokenReturnsBearer(t *testing.T) {
	tok, err := StaticToken("ory_at_abc").Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "ory_at_abc" {
		t.Fatalf("token = %q, want %q", tok, "ory_at_abc")
	}
}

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

// roundTripFunc adapts a function to http.RoundTripper so tests hand the client
// canned responses without a live server — the idiomatic Go HTTP fake. The fake
// receives the real *http.Request, so tests also assert the URL/query/headers built.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okJSON(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// testConn builds a Connector whose HTTP is served by fn, with a fixed Bearer.
func testConn(fn func(*http.Request) (*http.Response, error)) Connector {
	return New(&http.Client{Transport: roundTripFunc(fn)}, StaticToken("ory_at_x"))
}

// srcCfg is a resolved readai SourceConfig scoped to folder (empty = whole account).
func srcCfg(folder string) api.SourceConfig {
	return api.SourceConfig{Key: "acme-calls", Type: sourceType, FetchParams: config{Folder: folder}}
}

// existingLatest is a canned Existing whose Latest() the date filter reads.
type existingLatest struct {
	t  time.Time
	ok bool
}

func (e existingLatest) Latest() (time.Time, bool) { return e.t, e.ok }
func (existingLatest) HasHash(string) bool         { return false }
func (existingLatest) Has(string) bool             { return false }

// First run (no Latest): pulls all, maps fields, and sends auth + expand but NO date
// filter.
func TestPullFirstRunPullsAllAndMaps(t *testing.T) {
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[
			{"id":"m1","start_time_ms":1733800000000,"end_time_ms":1733803600000,"title":"Weekly sync","platform":"zoom","folders":["ACME"],"transcript":{"text":"[Alice]: hi"}}
		]}`), nil
	})

	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{ok: false}, nil)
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
		t.Fatalf("auth header = %q, want Bearer ory_at_x", got)
	}
	q := gotReq.URL.Query()
	if q.Get("limit") != "10" || q.Get("expand[]") != "transcript" {
		t.Fatalf("query = %v; want limit=10 & expand[]=transcript", q)
	}
	if q.Has("start_time_ms.gt") {
		t.Fatalf("first run must not send start_time_ms.gt; got %q", q.Get("start_time_ms.gt"))
	}
}

// First run with a `since` floor sends a server-side start_time_ms.gte and no .gt.
func TestPullFirstRunSinceSetsFloor(t *testing.T) {
	since := time.Date(2026, 7, 16, 0, 0, 0, 0, time.UTC)
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: config{Since: since}}
	if _, err := c.Pull(context.Background(), cfg, existingLatest{ok: false}, nil); err != nil {
		t.Fatal(err)
	}
	q := gotReq.URL.Query()
	if got := q.Get("start_time_ms.gte"); got != strconv.FormatInt(since.UnixMilli(), 10) {
		t.Fatalf("start_time_ms.gte = %q, want %d", got, since.UnixMilli())
	}
	if q.Has("start_time_ms.gt") {
		t.Fatalf("first run must not send .gt; got %q", q.Get("start_time_ms.gt"))
	}
}

// Once a watermark exists it wins over `since` (Latest is always >= since).
func TestPullLatestOverridesSince(t *testing.T) {
	latest := time.UnixMilli(1785430460899).UTC()
	since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: config{Since: since}}
	if _, err := c.Pull(context.Background(), cfg, existingLatest{t: latest, ok: true}, nil); err != nil {
		t.Fatal(err)
	}
	q := gotReq.URL.Query()
	if got := q.Get("start_time_ms.gt"); got != strconv.FormatInt(latest.UnixMilli(), 10) {
		t.Fatalf(".gt = %q, want %d (Latest wins)", got, latest.UnixMilli())
	}
	if q.Has("start_time_ms.gte") {
		t.Fatalf("must not send .gte when Latest exists; got %q", q.Get("start_time_ms.gte"))
	}
}

// With a prior item, the newest OccurredAt becomes the server-side start_time_ms.gt.
func TestPullSinceLatestSetsDateFilter(t *testing.T) {
	latest := time.UnixMilli(1733800000000).UTC()
	var gotReq *http.Request
	c := testConn(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return okJSON(`{"has_more":false,"data":[]}`), nil
	})

	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{t: latest, ok: true}, nil); err != nil {
		t.Fatal(err)
	}
	if got := gotReq.URL.Query().Get("start_time_ms.gt"); got != "1733800000000" {
		t.Fatalf("start_time_ms.gt = %q, want 1733800000000", got)
	}
}

// has_more drives cursor pagination: page 2's cursor is the last id of page 1, and
// items from all pages are returned.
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

	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if page2Cursor != "m2" {
		t.Fatalf("page-2 cursor = %q, want m2 (last id of page 1)", page2Cursor)
	}
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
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

	items, err := c.Pull(context.Background(), srcCfg("ACME"), existingLatest{}, nil)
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

	items, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].SourceID != "good" {
		t.Fatalf("got %+v, want only id=good", items)
	}
}

// A non-200 response fails the pull (the run records it; retry is the user's job).
func TestPullErrorsOnNon200(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Status: "429 Too Many Requests", Body: io.NopCloser(strings.NewReader("rate limited")), Header: make(http.Header)}, nil
	})
	if _, err := c.Pull(context.Background(), srcCfg(""), existingLatest{}, nil); err == nil {
		t.Fatal("want error on 429, got nil")
	}
}

// Fetch params of an unexpected type is a wiring bug and must error, not panic.
func TestPullRejectsWrongFetchParams(t *testing.T) {
	c := testConn(func(r *http.Request) (*http.Response, error) { return okJSON(`{}`), nil })
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: "not-a-config"}
	if _, err := c.Pull(context.Background(), cfg, existingLatest{}, nil); err == nil {
		t.Fatal("want error for wrong FetchParams type")
	}
}
