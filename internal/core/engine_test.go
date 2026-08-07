package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// --- fakes -----------------------------------------------------------------

// fakeStore embeds api.Store (nil) so any method Run does NOT use panics loudly if
// called — the test only implements the run loop's actual dependencies.
type fakeStore struct {
	api.Store
	cfg       api.ProjectConfig
	vaultPath string
	puts      []api.RawArtifact
	saved     map[string]string // source_key -> cursor token
	recorded  *api.RunReport
	refs      []api.ArtifactRef // returned by ArtifactsForWindow (for Payload)
	acked     api.Seq           // last watermark set via AdvanceIngested (idempotent MAX)
}

func (f *fakeStore) LoadConfig(string) (api.ProjectConfig, error) { return f.cfg, nil }
func (f *fakeStore) Project(string) (api.Project, error) {
	return api.Project{ID: f.cfg.ID, VaultPath: f.vaultPath}, nil
}
func (f *fakeStore) ExistingFor(string, string) (api.Existing, error) { return fakeExisting{}, nil }
func (f *fakeStore) CursorFor(string, string) (api.Cursor, error)     { return &fakeCursor{}, nil }
func (f *fakeStore) SaveCursor(_, key, tok string) error              { f.saved[key] = tok; return nil }
func (f *fakeStore) PutRawArtifact(a api.RawArtifact) error           { f.puts = append(f.puts, a); return nil }
func (f *fakeStore) RecordRun(r api.RunReport) error                  { f.recorded = &r; return nil }
func (f *fakeStore) ArtifactsForWindow(string, api.Window) ([]api.ArtifactRef, error) {
	return f.refs, nil
}
func (f *fakeStore) AdvanceIngested(_ string, upTo api.Seq) error {
	if upTo > f.acked { // mirror the real store's MAX semantics: never moves backward
		f.acked = upTo
	}
	return nil
}

type fakeExisting struct{}

func (fakeExisting) Latest() (time.Time, bool) { return time.Time{}, false }
func (fakeExisting) HasHash(string) bool       { return false }
func (fakeExisting) Has(string) bool           { return false }

type fakeCursor struct {
	cur     string
	changed bool
}

func (c *fakeCursor) Get() string { return c.cur }
func (c *fakeCursor) Set(t string) {
	if t != c.cur {
		c.cur, c.changed = t, true
	}
}
func (c *fakeCursor) Changed() bool { return c.changed }

type fakeBlobs struct{ files map[string][]byte }

func (b *fakeBlobs) Write(p string, d []byte) error { b.files[p] = d; return nil }
func (b *fakeBlobs) Read(p string) ([]byte, error)  { return b.files[p], nil }

type fakeConn struct {
	typ    string
	items  []api.RawContent
	err    error
	onPull func(api.Cursor) // optional: stage a cursor token during Pull
}

func (c fakeConn) Type() string                       { return c.typ }
func (c fakeConn) ParseConfig(yaml.Node) (any, error) { return nil, nil }
func (c fakeConn) Pull(_ context.Context, _ api.SourceConfig, _ api.Existing, cur api.Cursor) ([]api.RawContent, error) {
	if c.onPull != nil {
		c.onPull(cur)
	}
	return c.items, c.err
}

type fakeTransformer struct {
	name string
	fn   func(api.RawContent) (api.RawContent, error)
}

func (t fakeTransformer) Name() string { return t.name }
func (t fakeTransformer) Apply(_ context.Context, in api.RawContent) (api.RawContent, error) {
	return t.fn(in)
}

type recSink struct {
	started  []string
	finished []api.SourceReport
}

func (s *recSink) SourceStarted(k string)             { s.started = append(s.started, k) }
func (s *recSink) SourceFinished(sr api.SourceReport) { s.finished = append(s.finished, sr) }

// signalConn signals when its Pull is entered, so a test can observe whether the
// rate gate let the run reach Pull. Pull returns immediately with no items.
type signalConn struct {
	typ     string
	entered chan struct{}
}

func (c signalConn) Type() string                       { return c.typ }
func (c signalConn) ParseConfig(yaml.Node) (any, error) { return nil, nil }
func (c signalConn) Pull(context.Context, api.SourceConfig, api.Existing, api.Cursor) ([]api.RawContent, error) {
	c.entered <- struct{}{}
	return nil, nil
}

// windowConn models a backfilling connector: each Pull advances the cursor to the
// next step and returns that step's item; once the steps run out it returns nothing
// and does NOT advance, so the engine's loop stops. Proves the loop checkpoints per
// window and doesn't reprocess.
type windowConn struct {
	typ   string
	steps []struct{ cursor, item string }
	call  int // steps consumed
	pulls int // total Pull invocations (incl. the terminal no-advance one)
}

func (c *windowConn) Type() string                     { return c.typ }
func (*windowConn) ParseConfig(yaml.Node) (any, error) { return nil, nil }
func (c *windowConn) Pull(_ context.Context, _ api.SourceConfig, _ api.Existing, cur api.Cursor) ([]api.RawContent, error) {
	c.pulls++
	if c.call >= len(c.steps) {
		return nil, nil // no more windows → cursor unchanged → loop stops
	}
	s := c.steps[c.call]
	c.call++
	cur.Set(s.cursor)
	return []api.RawContent{{SourceID: s.item, Ext: "md", Bytes: []byte(s.item)}}, nil
}

// --- harness ---------------------------------------------------------------

// newEngine builds an engine with a permissive limiter (high default) so the run
// loop tests aren't gated. Gate behaviour is exercised via newEngineWithLimiter.
func newEngine(store api.Store, blobs api.Blobs, conns []api.Connector, trs []api.Transformer) *Engine {
	return newEngineWithLimiter(store, blobs, conns, trs, NewLimiter(nil, 1000))
}

func newEngineWithLimiter(store api.Store, blobs api.Blobs, conns []api.Connector, trs []api.Transformer, lim *Limiter) *Engine {
	cr := api.NewRegistry[api.Connector]()
	for _, c := range conns {
		cr.Register(c.Type(), c)
	}
	tr := api.NewRegistry[api.Transformer]()
	for _, t := range trs {
		tr.Register(t.Name(), t)
	}
	// run-loop tests don't compose manifests, so an empty writer registry is fine.
	return NewEngine(store, blobs, cr, tr, api.NewRegistry[api.ManifestWriter](), lim, nil)
}

// oneSourceCfg is a project with a single source landing in raw/refs/{source_id}.{ext}.
func oneSourceCfg(transform *api.TransformConfig) api.ProjectConfig {
	return api.ProjectConfig{
		ID: "p",
		Raw: api.FolderConfig{
			Sources: []api.SourceConfig{{
				Key: "s1", Type: "fake", Dest: "refs", NameTemplate: "{source_id}.{ext}", Transform: transform,
			}},
		},
	}
}

func newFakes(cfg api.ProjectConfig) (*fakeStore, *fakeBlobs) {
	return &fakeStore{cfg: cfg, vaultPath: "/vault", saved: map[string]string{}},
		&fakeBlobs{files: map[string][]byte{}}
}

// --- rate gate -------------------------------------------------------------

// The engine must acquire the per-type rate gate BEFORE calling Pull. With the
// type's only slot held, the run blocks at the gate and never reaches Pull;
// freeing the slot lets it through — proving the gate wraps Pull, keyed by
// src.Type.
func TestRunAcquiresRateGateBeforePull(t *testing.T) {
	entered := make(chan struct{}, 1)
	lim := NewLimiter(map[string]int{"fake": 1}, 10)
	store, blobs := newFakes(oneSourceCfg(nil)) // source type is "fake"
	e := newEngineWithLimiter(store, blobs, []api.Connector{signalConn{typ: "fake", entered: entered}}, nil, lim)

	// hold the only "fake" slot, so the run must block at the gate before Pull.
	rel, err := lim.Acquire(context.Background(), "fake")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		e.Run(context.Background(), "p", nil, false, api.NopSink{})
		close(done)
	}()

	select {
	case <-entered:
		t.Fatal("Pull ran while the type's gate was full — gate not acquired before Pull")
	case <-time.After(50 * time.Millisecond):
	}

	rel() // free the slot; the run proceeds through the gate into Pull
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("Pull did not run after the gate freed")
	}
	<-done
}

// --- tests -----------------------------------------------------------------

func TestRunHappyPathNoTransform(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(nil))
	conn := fakeConn{typ: "fake", items: []api.RawContent{
		{SourceID: "a", Ext: "md", MIME: "text/markdown", Bytes: []byte("A")},
		{SourceID: "b", Ext: "md", MIME: "text/markdown", Bytes: []byte("B")},
	}}
	e := newEngine(store, blobs, []api.Connector{conn}, nil)

	sink := &recSink{}
	report, err := e.Run(context.Background(), "p", nil, false, sink)
	if err != nil {
		t.Fatal(err)
	}

	if len(report.Sources) != 1 {
		t.Fatalf("want 1 source report, got %d", len(report.Sources))
	}
	sr := report.Sources[0]
	if sr.Key != "s1" || sr.Pulled != 2 || sr.Written != 2 || sr.Transformed != 0 || sr.Failed != 0 {
		t.Fatalf("source report = %+v", sr)
	}

	// files written at the resolved paths, verbatim
	wantA := filepath.Join("/vault", "raw", "refs", "a.md")
	wantB := filepath.Join("/vault", "raw", "refs", "b.md")
	if string(blobs.files[wantA]) != "A" || string(blobs.files[wantB]) != "B" {
		t.Fatalf("blobs = %v", blobs.files)
	}

	// index rows: pre-transform hash, provenance, path
	if len(store.puts) != 2 {
		t.Fatalf("want 2 index rows, got %d", len(store.puts))
	}
	got := store.puts[0]
	if got.ProjectID != "p" || got.SourceKey != "s1" || got.SourceType != "fake" || got.SourceID != "a" {
		t.Errorf("index provenance = %+v", got)
	}
	if got.ContentHash != hashBytes([]byte("A")) {
		t.Errorf("ContentHash = %q, want hash of source bytes", got.ContentHash)
	}
	if got.PayloadPath != wantA || got.NativeMIME != "text/markdown" {
		t.Errorf("index path/mime = %+v", got)
	}

	// run recorded; sink saw start + finish
	if store.recorded == nil {
		t.Error("RecordRun not called")
	}
	if len(sink.started) != 1 || sink.started[0] != "s1" {
		t.Errorf("sink.started = %v", sink.started)
	}
	if len(sink.finished) != 1 || sink.finished[0].Written != 2 {
		t.Errorf("sink.finished = %+v", sink.finished)
	}
}

func TestRunTransformHashesPreTransformBytes(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(&api.TransformConfig{Builtin: "up"}))
	conn := fakeConn{typ: "fake", items: []api.RawContent{
		{SourceID: "a", Ext: "md", Bytes: []byte("hi")},
	}}
	up := fakeTransformer{name: "up", fn: func(in api.RawContent) (api.RawContent, error) {
		in.Bytes = []byte("HI") // uppercased output; Ext unchanged
		return in, nil
	}}
	e := newEngine(store, blobs, []api.Connector{conn}, []api.Transformer{up})

	report, err := e.Run(context.Background(), "p", nil, false, &recSink{})
	if err != nil {
		t.Fatal(err)
	}
	sr := report.Sources[0]
	if sr.Written != 1 || sr.Transformed != 1 {
		t.Fatalf("source report = %+v", sr)
	}
	// transform OUTPUT is written...
	want := filepath.Join("/vault", "raw", "refs", "a.md")
	if string(blobs.files[want]) != "HI" {
		t.Errorf("written = %q, want transform output HI", blobs.files[want])
	}
	// ...but the index hash is of the PRE-transform bytes (detection key)
	if store.puts[0].ContentHash != hashBytes([]byte("hi")) {
		t.Errorf("ContentHash must be of pre-transform bytes")
	}
}

func TestRunPullErrorIsolatesSource(t *testing.T) {
	cfg := api.ProjectConfig{ID: "p", Raw: api.FolderConfig{Sources: []api.SourceConfig{
		{Key: "bad", Type: "bad", Dest: "refs", NameTemplate: "{source_id}.{ext}"},
		{Key: "good", Type: "good", Dest: "refs", NameTemplate: "{source_id}.{ext}"},
	}}}
	store, blobs := newFakes(cfg)
	bad := fakeConn{typ: "bad", err: errors.New("boom")}
	good := fakeConn{typ: "good", items: []api.RawContent{{SourceID: "g", Ext: "md", Bytes: []byte("G")}}}
	e := newEngine(store, blobs, []api.Connector{bad, good}, nil)

	report, err := e.Run(context.Background(), "p", nil, false, &recSink{})
	if err != nil {
		t.Fatalf("run itself must not fail: %v", err)
	}
	byKey := map[string]api.SourceReport{}
	for _, sr := range report.Sources {
		byKey[sr.Key] = sr
	}
	if b := byKey["bad"]; b.Written != 0 || len(b.Errors) == 0 {
		t.Errorf("bad source = %+v, want 0 written + an error", b)
	}
	if g := byKey["good"]; g.Written != 1 {
		t.Errorf("good source = %+v, want 1 written despite sibling failing", g)
	}
	if store.recorded == nil {
		t.Error("RecordRun must still be called after a source failure")
	}
}

func TestRunItemTransformErrorIsolatesItem(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(&api.TransformConfig{Builtin: "picky"}))
	conn := fakeConn{typ: "fake", items: []api.RawContent{
		{SourceID: "a", Ext: "md", Bytes: []byte("a")},
		{SourceID: "b", Ext: "md", Bytes: []byte("b")}, // this one fails to transform
		{SourceID: "c", Ext: "md", Bytes: []byte("c")},
	}}
	picky := fakeTransformer{name: "picky", fn: func(in api.RawContent) (api.RawContent, error) {
		if in.SourceID == "b" {
			return api.RawContent{}, errors.New("bad item")
		}
		return in, nil
	}}
	e := newEngine(store, blobs, []api.Connector{conn}, []api.Transformer{picky})

	report, err := e.Run(context.Background(), "p", nil, false, &recSink{})
	if err != nil {
		t.Fatal(err)
	}
	sr := report.Sources[0]
	if sr.Written != 2 || sr.Failed != 1 || sr.Transformed != 2 {
		t.Fatalf("source report = %+v (want 2 written, 1 failed, 2 transformed)", sr)
	}
	if _, ok := blobs.files[filepath.Join("/vault", "raw", "refs", "b.md")]; ok {
		t.Error("failed item must not be written to raw/")
	}
	if len(store.puts) != 2 {
		t.Errorf("want 2 index rows (b skipped), got %d", len(store.puts))
	}
}

func TestRunDryRunWritesNothing(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(nil))
	conn := fakeConn{
		typ:    "fake",
		items:  []api.RawContent{{SourceID: "a", Ext: "md", Bytes: []byte("A")}},
		onPull: func(c api.Cursor) { c.Set("tok") }, // even if the cursor advances...
	}
	e := newEngine(store, blobs, []api.Connector{conn}, nil)

	report, err := e.Run(context.Background(), "p", nil, true, &recSink{})
	if err != nil {
		t.Fatal(err)
	}
	sr := report.Sources[0]
	if sr.Pulled != 1 || sr.Written != 0 {
		t.Fatalf("dryRun report = %+v (want Pulled 1, Written 0)", sr)
	}
	if len(blobs.files) != 0 || len(store.puts) != 0 {
		t.Error("dryRun must not write files or index rows")
	}
	if len(store.saved) != 0 { // ...it is NOT persisted on a dry run
		t.Errorf("dryRun must not save the cursor, got %v", store.saved)
	}
}

// A single Pull that advances the cursor is saved after its items are written.
func TestRunSavesCursorWhenChanged(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(nil))
	conn := &windowConn{typ: "fake", steps: []struct{ cursor, item string }{{"tok-1", "a"}}}
	e := newEngine(store, blobs, []api.Connector{conn}, nil)

	if _, err := e.Run(context.Background(), "p", nil, false, &recSink{}); err != nil {
		t.Fatal(err)
	}
	if store.saved["s1"] != "tok-1" {
		t.Errorf("cursor = %q, want tok-1 saved after items written", store.saved["s1"])
	}
}

// The engine LOOPS Pull while the cursor keeps advancing (backfill windows): each
// window's items are written and the cursor saved, exactly once, until Pull stops
// advancing — no reprocessing.
func TestRunLoopsBackfillWindows(t *testing.T) {
	store, blobs := newFakes(oneSourceCfg(nil))
	conn := &windowConn{typ: "fake", steps: []struct{ cursor, item string }{
		{"bf:1", "a"}, {"bf:2", "b"}, {"live:3", "c"},
	}}
	e := newEngine(store, blobs, []api.Connector{conn}, nil)

	report, err := e.Run(context.Background(), "p", nil, false, &recSink{})
	if err != nil {
		t.Fatal(err)
	}
	sr := report.Sources[0]
	if sr.Pulled != 3 || sr.Written != 3 {
		t.Fatalf("report = %+v; want Pulled 3, Written 3 (one per window, no reprocess)", sr)
	}
	if conn.pulls != 4 { // 3 advancing windows + 1 terminal no-advance Pull
		t.Fatalf("Pull called %d times, want 4", conn.pulls)
	}
	if store.saved["s1"] != "live:3" {
		t.Fatalf("final cursor = %q, want live:3", store.saved["s1"])
	}
	if len(store.puts) != 3 {
		t.Fatalf("indexed %d artifacts, want 3 (a,b,c once each)", len(store.puts))
	}
}

func TestRunScopeFiltersSources(t *testing.T) {
	cfg := api.ProjectConfig{ID: "p", Raw: api.FolderConfig{Sources: []api.SourceConfig{
		{Key: "s1", Type: "fake", Dest: "a", NameTemplate: "{source_id}.{ext}"},
		{Key: "s2", Type: "fake", Dest: "b", NameTemplate: "{source_id}.{ext}"},
	}}}
	store, blobs := newFakes(cfg)
	conn := fakeConn{typ: "fake", items: []api.RawContent{{SourceID: "x", Ext: "md", Bytes: []byte("X")}}}
	e := newEngine(store, blobs, []api.Connector{conn}, nil)

	report, err := e.Run(context.Background(), "p", []string{"s2"}, false, &recSink{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Sources) != 1 || report.Sources[0].Key != "s2" {
		t.Fatalf("scope should run only s2, got %+v", report.Sources)
	}
}

// --- Payload (on-demand compose) -------------------------------------------

// captureWriter records what the engine hands the ManifestWriter, so we can assert
// the compose step (path relativity, window pass-through) without depending on any
// concrete manifest format.
type captureWriter struct {
	gotRefs []api.ArtifactRef
	gotCfg  api.OutputConfig
}

func (*captureWriter) Name() string { return "fake" }
func (w *captureWriter) Render(refs []api.ArtifactRef, cfg api.OutputConfig) (string, error) {
	w.gotRefs, w.gotCfg = refs, cfg
	return "RENDERED", nil
}

func payloadEngine(store api.Store, mr *api.Registry[api.ManifestWriter]) *Engine {
	return NewEngine(store, &fakeBlobs{files: map[string][]byte{}},
		api.NewRegistry[api.Connector](), api.NewRegistry[api.Transformer](), mr, NewLimiter(nil, 1), nil)
}

// Payload resolves the configured writer, converts index paths to vault-relative,
// and passes the config's window through.
func TestPayloadComposesVaultRelativeRefs(t *testing.T) {
	occ := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	store := &fakeStore{
		cfg:       api.ProjectConfig{ID: "p", Output: api.OutputConfig{Format: "fake", Window: api.WindowLatest}},
		vaultPath: "/vault",
		refs:      []api.ArtifactRef{{SourceKey: "acme", SourceType: "readai", Path: "/vault/raw/transcripts/2026-07/x.txt", OccurredAt: &occ}},
	}
	w := &captureWriter{}
	mr := api.NewRegistry[api.ManifestWriter]()
	mr.Register(w.Name(), w)

	out, err := payloadEngine(store, mr).Payload("p")
	if err != nil {
		t.Fatal(err)
	}
	if out != "RENDERED" {
		t.Fatalf("out = %q, want RENDERED (from the resolved writer)", out)
	}
	if len(w.gotRefs) != 1 || w.gotRefs[0].Path != "raw/transcripts/2026-07/x.txt" {
		t.Fatalf("writer got path %q; want vault-relative raw/transcripts/2026-07/x.txt", w.gotRefs[0].Path)
	}
	if w.gotCfg.Window != api.WindowLatest {
		t.Fatalf("writer got window %q, want latest", w.gotCfg.Window)
	}
}

// An unregistered output format is a clear error, not a panic.
func TestPayloadErrorsOnUnknownWriter(t *testing.T) {
	store := &fakeStore{cfg: api.ProjectConfig{ID: "p", Output: api.OutputConfig{Format: "nope"}}, vaultPath: "/vault"}
	if _, err := payloadEngine(store, api.NewRegistry[api.ManifestWriter]()).Payload("p"); err == nil {
		t.Fatal("want error for unregistered writer")
	}
}

// PendingStatus summarizes the delta: count, the ack Mark (max Seq), and the newest
// source date among pending items.
func TestPendingStatus(t *testing.T) {
	older := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	store := &fakeStore{refs: []api.ArtifactRef{
		{SourceKey: "a", Seq: 3, OccurredAt: &older},
		{SourceKey: "b", Seq: 7, OccurredAt: &newer}, // highest seq + latest date
		{SourceKey: "c", Seq: 5, OccurredAt: &older},
	}}
	st, err := payloadEngine(store, nil).PendingStatus("p")
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending != 3 {
		t.Fatalf("Pending = %d, want 3", st.Pending)
	}
	if st.Mark != 7 {
		t.Fatalf("Mark = %d, want 7 (max Seq in the delta)", st.Mark)
	}
	if st.LatestOccurred == nil || !st.LatestOccurred.Equal(newer) {
		t.Fatalf("LatestOccurred = %v, want %v", st.LatestOccurred, newer)
	}
}

// Nothing pending → zero-value status (Mark 0, no date), so an agent skips the ack.
func TestPendingStatusEmpty(t *testing.T) {
	st, err := payloadEngine(&fakeStore{}, nil).PendingStatus("p")
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending != 0 || st.Mark != 0 || st.LatestOccurred != nil {
		t.Fatalf("empty delta = %+v, want zero-value status", st)
	}
}

// Ack advances the watermark to the mark and is idempotent: a lower/repeated mark never
// moves it backward (the real store takes MAX).
func TestAckAdvancesWatermarkIdempotently(t *testing.T) {
	store := &fakeStore{}
	e := payloadEngine(store, nil)
	if err := e.Ack("p", 7); err != nil {
		t.Fatal(err)
	}
	if store.acked != 7 {
		t.Fatalf("acked = %d, want 7", store.acked)
	}
	if err := e.Ack("p", 4); err != nil { // stale mark
		t.Fatal(err)
	}
	if store.acked != 7 {
		t.Fatalf("acked = %d after stale ack, want 7 (never moves backward)", store.acked)
	}
}
