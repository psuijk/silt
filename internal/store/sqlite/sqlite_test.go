package sqlite

import (
	"path/filepath"
	"testing"
)

func TestOpenRunsMigrations(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, tbl := range []string{"project", "cursor", "raw_artifact", "source_cache", "ingest_watermark", "run", "job"} {
		var name string
		if err := s.db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl,
		).Scan(&name); err != nil {
			t.Errorf("table %q missing after migrate: %v", tbl, err)
		}
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")

	s1, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()

	// Re-opening an already-migrated DB must be a no-op, not an error.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("re-open of migrated DB failed: %v", err)
	}
	s2.Close()
}
