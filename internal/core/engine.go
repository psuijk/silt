package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// Engine owns silt's orchestration (§8.1). Every seam it drives is injected by
// construction — the same Engine serves CLI, cron, and webhook worker; only the
// (project, sources) scope of a Run differs. It holds no per-run state.
type Engine struct {
	store        api.Store
	blobs        api.Blobs
	connectors   *api.Registry[api.Connector]
	transformers *api.Registry[api.Transformer]
	manifests    *api.Registry[api.ManifestWriter]
	resolver     PathResolver
	limiter      *Limiter
	// defaultTransforms maps a fetched content MIME to a built-in transformer name applied
	// when a source declares no transform of its own (e.g. docx → docx_to_md). Keeps the
	// "obvious" conversions automatic while leaving the transform seam overridable.
	defaultTransforms map[string]string
}

// NewEngine wires the engine's dependencies. The registries are the populated
// connector/transformer sets (impls register at init(), §4.6); the resolver is
// pure and stateless (§6.2). The limiter is the process-global per-source-type
// rate gate (§8.2) — shared across all concurrent runs, so callers can fire many
// runs at once and let the gate cap per-API concurrency.
func NewEngine(
	store api.Store,
	blobs api.Blobs,
	connectors *api.Registry[api.Connector],
	transformers *api.Registry[api.Transformer],
	manifests *api.Registry[api.ManifestWriter],
	limiter *Limiter,
	defaultTransforms map[string]string,
) *Engine {
	return &Engine{
		store:             store,
		blobs:             blobs,
		connectors:        connectors,
		defaultTransforms: defaultTransforms,
		transformers:      transformers,
		manifests:         manifests,
		limiter:           limiter,
	}
}

// Run executes one ingestion pass over a project and returns its RunReport (§8.1).
// It is identical whether called by CLI, cron, or a webhook worker — only scope
// differs: sources, if non-empty, restricts the pass to those source keys (nil =
// all). dryRun detects and reports what WOULD change without writing. sink observes
// per-source progress live (api.NopSink for callers that don't care).
//
// Failure is isolated: a source that fails to pull is recorded as an error on its
// SourceReport and the pass continues — a source or item never fails the run (§8.1).
func (e *Engine) Run(ctx context.Context, project string, sources []string, dryRun bool, sink api.ProgressSink) (api.RunReport, error) {
	cfg, err := e.store.LoadConfig(project)
	if err != nil {
		return api.RunReport{}, err
	}
	proj, err := e.store.Project(project) // the vault path → raw/ root for writes
	if err != nil {
		return api.RunReport{}, err
	}

	r := &run{
		project: project,
		rawRoot: filepath.Join(proj.VaultPath, "raw"),
		scope:   scopeSet(sources),
		dryRun:  dryRun,
		report:  newRunReport(project), // PROJECT lifecycle begins
		sink:    sink,
	}

	e.walk(ctx, r, cfg.Raw) // nested folder walk from the raw/ root (0012)

	report := r.report.finish()
	if err := e.store.RecordRun(report); err != nil { // PROJECT finalize: record the run
		return report, err
	}
	return report, nil
}

// Payload composes a project's manifest ON DEMAND (0011) — a query result, not a
// per-run artifact, so nothing accumulates. Read-only; safe to call any time. The UI
// uses the project's configured window; the agent surface uses PendingPayload.
func (e *Engine) Payload(project string) (string, error) {
	text, _, err := e.composePayload(project, "") // "" = honor the project's configured window
	return text, err
}

// PendingPayload composes the agent-facing payload (0021): the delta since the last
// ingestion, plus its ingestion mark (max Seq among the refs; 0 if none). It forces the
// since_last_ingestion window so the mark the agent acks back describes exactly the set
// it was shown, regardless of the project's configured window.
func (e *Engine) PendingPayload(project string) (string, api.Seq, error) {
	return e.composePayload(project, api.WindowSinceLastIngestion)
}

// composePayload reads the index rows for a window, rewrites their paths vault-relative
// (the writer's input contract), and renders them via the configured ManifestWriter —
// returning the text plus the ingestion mark (max Seq among the refs). window overrides
// which slice to render; "" honors the project's configured Output.Window. The effective
// window drives BOTH the query and the OutputConfig handed to the writer, so the
// manifest's "how to read me" wording always matches the rows it lists.
func (e *Engine) composePayload(project string, window api.Window) (string, api.Seq, error) {
	cfg, err := e.store.LoadConfig(project)
	if err != nil {
		return "", 0, err
	}
	proj, err := e.store.Project(project) // vault path → make artifact paths relative to it
	if err != nil {
		return "", 0, err
	}
	out := cfg.Output
	if window != "" {
		out.Window = window
	}
	refs, err := e.store.ArtifactsForWindow(project, out.Window)
	if err != nil {
		return "", 0, err
	}
	// Rewrite absolute index paths to vault-relative ("raw/…"), tracking the max Seq in
	// the same pass — that's the ingestion mark. An unrelatable path is left as-is.
	var mark api.Seq
	for i := range refs {
		if refs[i].Seq > mark {
			mark = refs[i].Seq
		}
		if rel, err := filepath.Rel(proj.VaultPath, refs[i].Path); err == nil {
			refs[i].Path = filepath.ToSlash(rel)
		}
	}

	format := out.Format
	if format == "" {
		format = "markdown_manifest" // default writer when a project omits output.format
	}
	writer, ok := e.manifests.Get(format)
	if !ok {
		return "", 0, fmt.Errorf("no manifest writer registered for %q", format)
	}
	text, err := writer.Render(refs, out)
	return text, mark, err
}

// PendingStatus reports a project's un-ingested delta (0021): the count, the ack Mark
// (max Seq in the delta), and the newest source date among pending items. It is the
// cheap "should I ingest?" check the agent surface exposes as silt_status — it composes
// no payload text, just reads the delta refs. Nothing pending → zero-value status.
func (e *Engine) PendingStatus(project string) (api.PendingStatus, error) {
	refs, err := e.store.ArtifactsForWindow(project, api.WindowSinceLastIngestion)
	if err != nil {
		return api.PendingStatus{}, err
	}
	st := api.PendingStatus{Pending: len(refs)}
	for i := range refs {
		if refs[i].Seq > st.Mark {
			st.Mark = refs[i].Seq
		}
		when := refs[i].FetchedAt
		if refs[i].OccurredAt != nil {
			when = *refs[i].OccurredAt
		}
		if st.LatestOccurred == nil || when.After(*st.LatestOccurred) {
			w := when
			st.LatestOccurred = &w
		}
	}
	return st, nil
}

// Ack advances a project's ingestion watermark to mark (0011/0021) — the ONLY operation
// that does; a run never advances it. The mark is the value the consumer read from its
// payload (max Seq in that delta), so silt marks exactly what the agent saw, not
// whatever is pending now. Idempotent: AdvanceIngested takes MAX, so a stale or repeated
// mark is a no-op and never moves the watermark backward.
func (e *Engine) Ack(project string, mark api.Seq) error {
	return e.store.AdvanceIngested(project, mark)
}

// run is the per-pass state threaded through the folder walk, so the walk and the
// per-source steps aren't many-argument functions. The Engine itself stays
// stateless across runs (§8.1).
type run struct {
	project string
	rawRoot string          // absolute raw/ root under the project's vault (write target)
	scope   map[string]bool // which source keys to run; nil = all
	dryRun  bool
	report  *runReport
	sink    api.ProgressSink
}

// walk descends the raw/ folder tree depth-first, running each in-scope source
// under its folder's begin/finalize lifecycle (§8.2). The hooks are committed but
// empty in v1 — folder transform defaults and retention land on them later (§8.1).
func (e *Engine) walk(ctx context.Context, r *run, f api.FolderConfig) {
	fctx := beginFolder(f) // FOLDER begin — reserved (empty in v1)
	// KNOWN LIMITATION — v1 runs sources within a run SEQUENTIALLY. A source
	// blocked on the per-type rate gate (runSource → Limiter.Acquire) head-of-line
	// blocks this run's later sources, even ones whose type is free. Deliberate for
	// v1 (cross-run parallelism keeps APIs saturated), but this is the FIRST planned
	// optimization once serve works: fan each in-scope source out to its own
	// goroutine — the gate already makes that safe — with concurrent SourceReport
	// aggregation + a thread-safe sink. See architecture.md §13. Prioritized TODO,
	// not a permanent choice.
	for _, src := range f.Sources {
		if r.inScope(src.Key) {
			e.runSource(ctx, r, fctx, src)
		}
	}
	for _, sub := range f.Folders {
		e.walk(ctx, r, sub)
	}
	fctx.finalize() // FOLDER finalize — reserved (no-op in v1)
}

// runSource is one source's unit of work — SOURCE has no lifecycle hook, on purpose
// (§8.2). Detection is a black box: the loop resolves the connector, hands it the
// scoped views, and takes whatever Pull returns. Every failure here is isolated to
// this source — recorded as an error on its report, never failing the run (§8.1).
func (e *Engine) runSource(ctx context.Context, r *run, fctx folderCtx, src api.SourceConfig) {
	r.sink.SourceStarted(src.Key)
	sr := api.SourceReport{Key: src.Key}
	log := slog.With("project", r.project, "source", src.Key, "type", src.Type)
	log.Info("source: start")
	defer func() {
		log.Info("source: done",
			"pulled", sr.Pulled, "written", sr.Written,
			"transformed", sr.Transformed, "failed", sr.Failed, "errors", sr.Errors)
		r.report.add(sr)
		r.sink.SourceFinished(sr)
	}()

	conn, ok := e.connectors.Get(src.Type)
	if !ok {
		sr.Errors = append(sr.Errors, fmt.Sprintf("no connector registered for type %q", src.Type))
		return
	}

	// decode this connector's own fetch params from its `config:` block (§4.1).
	params, err := conn.ParseConfig(src.RawConfig)
	if err != nil {
		sr.Errors = append(sr.Errors, fmt.Sprintf("parse config: %v", err))
		return
	}
	src.FetchParams = params

	// per-source detection views, scoped by source_key (§4.3).
	existing, err := e.store.ExistingFor(r.project, src.Key)
	if err != nil {
		sr.Errors = append(sr.Errors, fmt.Sprintf("load existing: %v", err))
		return
	}
	cursor, err := e.store.CursorFor(r.project, src.Key)
	if err != nil {
		sr.Errors = append(sr.Errors, fmt.Sprintf("load cursor: %v", err))
		return
	}

	// PULL LOOP (0019). Most connectors run once (steady-state, cursor static); a
	// source doing deep backfill returns one ascending window per Pull and advances
	// the cursor, so we loop — writing items and saving the cursor after EACH window —
	// until Pull stops advancing it (steady-state, or backfill caught up). Checkpointing
	// per window makes a big history load incremental and resumable: a crashed run just
	// re-detects next time from the last saved frontier (§4.3/§8.1).
	for windows := 0; ; windows++ {
		if windows >= maxPullWindows { // backstop against a non-advancing-cursor bug
			sr.Errors = append(sr.Errors, fmt.Sprintf("pull loop exceeded %d windows — aborting", maxPullWindows))
			return
		}
		before := cursor.Get()

		// Per-source-type rate gate (§8.2): held only across Pull (the API call), and
		// re-acquired per window so concurrent runs can interleave between windows.
		release, err := e.limiter.Acquire(ctx, src.Type)
		if err != nil {
			sr.Errors = append(sr.Errors, fmt.Sprintf("rate gate: %v", err))
			return
		}
		news, err := conn.Pull(ctx, src, existing, cursor) // DETECTION lives in Pull
		release()
		if err != nil {
			sr.Errors = append(sr.Errors, fmt.Sprintf("pull: %v", err))
			return
		}
		sr.Pulled += len(news)
		log.Debug("source: pull window",
			"window", windows, "cursor_before", before, "cursor_after", cursor.Get(),
			"pulled", len(news))

		if r.dryRun {
			return // plan one window only: nothing written, cursor not advanced
		}

		e.applyItems(ctx, r, fctx, src, news, &sr) // item pipeline

		// Continue only if this Pull ADVANCED the cursor (more backfill to do); persist
		// each advance so the next run resumes from it. Value comparison, not Changed(),
		// because Changed() is against load-time and never resets across iterations.
		if cursor.Get() == before {
			return // cursor static → steady-state, or backfill complete
		}
		if err := e.store.SaveCursor(r.project, src.Key, cursor.Get()); err != nil {
			sr.Errors = append(sr.Errors, fmt.Sprintf("save cursor: %v", err))
			return
		}
	}
}

// maxPullWindows bounds the Pull loop — a backstop against a connector bug that keeps
// advancing the cursor without converging. ~10k windows is >200 years of 30-day
// backfill, far beyond any real source.
const maxPullWindows = 10000

// applyItems runs the fixed per-item pipeline for each pulled item (§8.1). A per-item
// failure (e.g. a transform error) fails only that item — no raw/ artifact is written
// for it, and the loop continues (§8.1).
func (e *Engine) applyItems(ctx context.Context, r *run, fctx folderCtx, src api.SourceConfig, items []api.RawContent, sr *api.SourceReport) {
	for _, item := range items {
		if err := e.applyItem(ctx, r, fctx, src, item, sr); err != nil {
			sr.Failed++
			sr.Errors = append(sr.Errors, fmt.Sprintf("item %q: %v", item.SourceID, err))
			continue
		}
		sr.Written++
	}
}

// applyItem is the fixed pipeline for one item: transform (if declared) → resolve
// path → write raw/ → index. The transform output IS the raw/ file; with no
// transform the fetched bytes are written verbatim — there is no derived/ layer
// (0007). The index row's ContentHash is the SOURCE (pre-transform) hash, the
// detection key (0007/0015).
func (e *Engine) applyItem(ctx context.Context, r *run, fctx folderCtx, src api.SourceConfig, item api.RawContent, sr *api.SourceReport) error {
	srcHash := hashBytes(item.Bytes) // pre-transform hash — the detection key
	fetchedAt := time.Now()

	content := item
	t, err := e.transformerFor(src, item) // explicit transform, else a MIME default (e.g. docx)
	if err != nil {
		return err
	}
	if t != nil {
		content, err = t.Apply(ctx, item)
		if err != nil {
			return fmt.Errorf("transform: %w", err)
		}
		sr.Transformed++
	}

	path, err := e.resolver.Resolve(r.rawRoot, src.Dest, src.NameTemplate, ResolveInput{
		SourceID:   item.SourceID,
		Ext:        content.Ext,
		OccurredAt: item.OccurredAt,
		FetchedAt:  fetchedAt,
		Title:      item.Title,
		Metadata:   item.Metadata,
	})
	if err != nil {
		return err
	}
	if err := e.blobs.Write(path, content.Bytes); err != nil { // atomic overwrite (0015)
		return fmt.Errorf("write: %w", err)
	}

	// UPSERT keyed by (project, source_key, source_id); the store bumps Seq (0015).
	if err := e.store.PutRawArtifact(api.RawArtifact{
		ProjectID:   r.project,
		SourceKey:   src.Key,
		SourceType:  src.Type,
		SourceID:    item.SourceID,
		FetchedAt:   fetchedAt,
		OccurredAt:  item.OccurredAt,
		NativeMIME:  item.MIME,
		ContentHash: srcHash,
		PayloadPath: path,
		Title:       item.Title,
		Metadata:    item.Metadata,
	}); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// transformerFor picks the transformer for an item: the source's explicitly declared
// transform if any; otherwise a built-in default keyed by the fetched content's MIME
// (e.g. a downloaded .docx → docx_to_md). Returns nil when neither applies — the fetched
// bytes are then written verbatim.
func (e *Engine) transformerFor(src api.SourceConfig, item api.RawContent) (api.Transformer, error) {
	if src.Transform != nil { // v1: source transform only; folder defaults + cache retention are M6
		return e.resolveTransformer(src.Transform)
	}
	if name, ok := e.defaultTransforms[item.MIME]; ok {
		tr, ok := e.transformers.Get(name)
		if !ok {
			return nil, fmt.Errorf("no transformer registered for default %q", name)
		}
		return tr, nil
	}
	return nil, nil
}

// resolveTransformer maps a source's TransformConfig to a registered Transformer.
// Built-ins resolve from the registry; the external Exec path (§5) is not built yet.
func (e *Engine) resolveTransformer(t *api.TransformConfig) (api.Transformer, error) {
	if t.Builtin != "" {
		tr, ok := e.transformers.Get(t.Builtin)
		if !ok {
			return nil, fmt.Errorf("no transformer registered for %q", t.Builtin)
		}
		return tr, nil
	}
	return nil, fmt.Errorf("exec transform not yet supported")
}

// hashBytes is the source (pre-transform) content hash used for detection (0007).
func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// inScope reports whether a source key is in this run's scope (nil scope = all).
func (r *run) inScope(key string) bool { return r.scope == nil || r.scope[key] }

// scopeSet turns a source-key filter into a set; empty/nil means "all sources".
func scopeSet(sources []string) map[string]bool {
	if len(sources) == 0 {
		return nil
	}
	set := make(map[string]bool, len(sources))
	for _, s := range sources {
		set[s] = true
	}
	return set
}

// folderCtx is a folder's lifecycle state (§8.2). In v1 it carries nothing yet:
// beginFolder is where folder-level transform defaults / cache retention will
// resolve, and finalize is where retention prune will run (both M6). The structure
// is committed now so that policy has a home without reshaping the loop (§8.1).
type folderCtx struct{}

func beginFolder(api.FolderConfig) folderCtx { return folderCtx{} }
func (folderCtx) finalize()                  {}
