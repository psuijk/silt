package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// PutRawArtifact upserts one artifact, keyed by (project, source_key, source_id):
// a changed item overwrites its row (latest-only, 0015) and gets a bumped seq so it
// re-enters the pending window. seq is monotonic per project.
func (s *Store) PutRawArtifact(a api.RawArtifact) error {
	meta := "{}"
	if len(a.Metadata) > 0 {
		b, err := json.Marshal(a.Metadata)
		if err != nil {
			return fmt.Errorf("store: PutRawArtifact %q: metadata: %w", a.SourceID, err)
		}
		meta = string(b)
	}
	var occurred any
	if a.OccurredAt != nil {
		occurred = *a.OccurredAt
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: PutRawArtifact: begin: %w", err)
	}
	defer tx.Rollback()

	var nextSeq int64
	if err := tx.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM raw_artifact WHERE project=?`, a.ProjectID,
	).Scan(&nextSeq); err != nil {
		return fmt.Errorf("store: PutRawArtifact: next seq: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT INTO raw_artifact
		  (project, source_key, source_type, source_id, seq, fetched_at, occurred_at,
		   mime, content_hash, payload_path, title, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project, source_key, source_id) DO UPDATE SET
		  source_type=excluded.source_type, seq=excluded.seq, fetched_at=excluded.fetched_at,
		  occurred_at=excluded.occurred_at, mime=excluded.mime, content_hash=excluded.content_hash,
		  payload_path=excluded.payload_path, title=excluded.title, metadata_json=excluded.metadata_json`,
		a.ProjectID, a.SourceKey, a.SourceType, a.SourceID, nextSeq, a.FetchedAt, occurred,
		a.NativeMIME, a.ContentHash, a.PayloadPath, a.Title, meta,
	); err != nil {
		return fmt.Errorf("store: PutRawArtifact %q: %w", a.SourceID, err)
	}
	return tx.Commit()
}

// ArtifactsForWindow returns pointer refs for the window (§4.4). Latest-only means
// "latest" and "all" are the same set (one row per item); "" defaults to the delta.
func (s *Store) ArtifactsForWindow(project string, w api.Window) ([]api.ArtifactRef, error) {
	q := `SELECT source_key, source_type, payload_path, title, occurred_at, fetched_at, seq
	      FROM raw_artifact WHERE project=?`
	args := []any{project}

	switch w {
	case api.WindowSinceLastIngestion, "":
		q += ` AND seq > COALESCE((SELECT seq FROM ingest_watermark WHERE project=?), 0)`
		args = append(args, project)
	case api.WindowLatest, api.WindowAll:
		// no extra filter — latest-only keeps one (current) row per item (0015)
	default:
		return nil, fmt.Errorf("store: ArtifactsForWindow: unknown window %q", w)
	}
	q += ` ORDER BY COALESCE(occurred_at, fetched_at), source_key`

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: ArtifactsForWindow: %w", err)
	}
	defer rows.Close()

	var out []api.ArtifactRef
	for rows.Next() {
		var r api.ArtifactRef
		var occ sql.NullTime
		if err := rows.Scan(&r.SourceKey, &r.SourceType, &r.Path, &r.Title, &occ, &r.FetchedAt, &r.Seq); err != nil {
			return nil, fmt.Errorf("store: ArtifactsForWindow scan: %w", err)
		}
		if occ.Valid {
			t := occ.Time
			r.OccurredAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type existing struct {
	db                 *sql.DB
	project, sourceKey string
}

// ExistingFor returns a read-only detection view scoped to one source (§4.1).
func (s *Store) ExistingFor(project, sourceKey string) (api.Existing, error) {
	return existing{db: s.db, project: project, sourceKey: sourceKey}, nil
}

// Latest is the semantic timestamp (OccurredAt else FetchedAt) of the newest
// indexed artifact for this source; ok is false if there are none.
func (e existing) Latest() (time.Time, bool) {
	// Select the raw columns (which round-trip cleanly) and sort by the semantic
	// timestamp; scanning MAX(COALESCE(...)) directly loses the driver's time
	// affinity, so we pick occurred-else-fetched in Go instead.
	var occ sql.NullTime
	var fetched time.Time
	if err := e.db.QueryRow(
		`SELECT occurred_at, fetched_at FROM raw_artifact
		   WHERE project=? AND source_key=?
		   ORDER BY COALESCE(occurred_at, fetched_at) DESC LIMIT 1`,
		e.project, e.sourceKey,
	).Scan(&occ, &fetched); err != nil {
		return time.Time{}, false
	}
	if occ.Valid {
		return occ.Time, true
	}
	return fetched, true
}

func (e existing) HasHash(hash string) bool { return e.count("content_hash=?", hash) }
func (e existing) Has(sourceID string) bool { return e.count("source_id=?", sourceID) }

// count runs a scoped existence check; cond is a fixed column predicate, not input.
func (e existing) count(cond, val string) bool {
	var n int
	_ = e.db.QueryRow(
		`SELECT COUNT(1) FROM raw_artifact WHERE project=? AND source_key=? AND `+cond,
		e.project, e.sourceKey, val,
	).Scan(&n)
	return n > 0
}

// CursorFor loads a source's opaque token into a Cursor (§4.3). Empty if none yet.
func (s *Store) CursorFor(project, sourceKey string) (api.Cursor, error) {
	var tok string
	err := s.db.QueryRow(`SELECT token FROM cursor WHERE project=? AND source_key=?`, project, sourceKey).Scan(&tok)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("store: CursorFor %s/%s: %w", project, sourceKey, err)
	}
	return &cursor{initial: tok, current: tok}, nil
}

// SaveCursor persists a source's token (only token connectors call this, §4.3).
func (s *Store) SaveCursor(project, sourceKey, token string) error {
	if _, err := s.db.Exec(`
		INSERT INTO cursor (project, source_key, token) VALUES (?, ?, ?)
		ON CONFLICT(project, source_key) DO UPDATE SET token=excluded.token, updated_at=CURRENT_TIMESTAMP`,
		project, sourceKey, token,
	); err != nil {
		return fmt.Errorf("store: SaveCursor %s/%s: %w", project, sourceKey, err)
	}
	return nil
}

type cursor struct{ initial, current string }

func (c *cursor) Get() string   { return c.current }
func (c *cursor) Set(t string)  { c.current = t }
func (c *cursor) Changed() bool { return c.current != c.initial }

// LastIngested returns the ingestion watermark for a project (0 if never ingested).
func (s *Store) LastIngested(project string) (api.Seq, error) {
	var seq int64
	err := s.db.QueryRow(`SELECT seq FROM ingest_watermark WHERE project=?`, project).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: LastIngested %q: %w", project, err)
	}
	return api.Seq(seq), nil
}

// AdvanceIngested moves the watermark forward on an ingestion ack (0011). It never
// regresses (a stale ack can't lower it).
func (s *Store) AdvanceIngested(project string, upTo api.Seq) error {
	if _, err := s.db.Exec(`
		INSERT INTO ingest_watermark (project, seq) VALUES (?, ?)
		ON CONFLICT(project) DO UPDATE SET seq=MAX(ingest_watermark.seq, excluded.seq), updated_at=CURRENT_TIMESTAMP`,
		project, int64(upTo),
	); err != nil {
		return fmt.Errorf("store: AdvanceIngested %q: %w", project, err)
	}
	return nil
}

// RecordRun appends a run-history row.
func (s *Store) RecordRun(r api.RunReport) error {
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("store: RecordRun: %w", err)
	}
	if _, err := s.db.Exec(`
		INSERT INTO run (project, started_at, finished_at, report_json) VALUES (?, ?, ?, ?)`,
		r.ProjectID, r.StartedAt, r.FinishedAt, string(b),
	); err != nil {
		return fmt.Errorf("store: RecordRun %q: %w", r.ProjectID, err)
	}
	return nil
}

// LastRun returns when a project's most recent run finished (ok=false if it has
// never run). Powers the UI's "last updated".
func (s *Store) LastRun(project string) (time.Time, bool, error) {
	var t time.Time
	err := s.db.QueryRow(
		`SELECT finished_at FROM run WHERE project=? ORDER BY finished_at DESC LIMIT 1`, project,
	).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: LastRun %q: %w", project, err)
	}
	return t, true, nil
}

// LastRunReport returns the full report of a project's most recent run (ok=false if it
// has never run) — powers the UI's "last run" per-source outcomes + errors, which must
// survive an app restart (they are read from history, not live progress).
func (s *Store) LastRunReport(project string) (api.RunReport, bool, error) {
	var rj string
	err := s.db.QueryRow(
		`SELECT report_json FROM run WHERE project=? ORDER BY finished_at DESC LIMIT 1`, project,
	).Scan(&rj)
	if errors.Is(err, sql.ErrNoRows) {
		return api.RunReport{}, false, nil
	}
	if err != nil {
		return api.RunReport{}, false, fmt.Errorf("store: LastRunReport %q: %w", project, err)
	}
	var rep api.RunReport
	if err := json.Unmarshal([]byte(rj), &rep); err != nil {
		return api.RunReport{}, false, fmt.Errorf("store: LastRunReport %q: decode: %w", project, err)
	}
	return rep, true, nil
}

// PutSourceCache is the OPTIONAL pre-transform source cache (0007) — an M6 feature.
// It is unimplemented and unused in v1 (no source declares cache retention and the
// item pipeline never calls it); the method exists only to satisfy api.Store. The
// source_cache table and SourceCache↔row mapping (seq vs id) are settled in M6.
func (s *Store) PutSourceCache(api.SourceCache) error {
	return errors.New("store: PutSourceCache not implemented (M6)")
}
