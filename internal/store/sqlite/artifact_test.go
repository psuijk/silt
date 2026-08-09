package sqlite

import (
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

var fetched = time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)

func art(project, sk, sid, hash, path, title string) api.RawArtifact {
	return api.RawArtifact{
		ProjectID: project, SourceKey: sk, SourceType: "gdoc", SourceID: sid,
		FetchedAt: fetched, NativeMIME: "text/markdown", ContentHash: hash,
		PayloadPath: path, Title: title,
	}
}

func TestPutAndArtifactsForWindow(t *testing.T) {
	s := openTemp(t)
	if err := s.PutRawArtifact(art("p", "gdocs", "A", "h1", "references/a.md", "Doc A")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRawArtifact(art("p", "gdocs", "B", "h2", "references/b.md", "Doc B")); err != nil {
		t.Fatal(err)
	}
	refs, err := s.ArtifactsForWindow("p", api.WindowLatest)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("want 2 refs, got %d", len(refs))
	}
	found := false
	for _, r := range refs {
		if r.Path == "references/a.md" && r.Title == "Doc A" && r.SourceKey == "gdocs" && r.SourceType == "gdoc" {
			found = true
		}
	}
	if !found {
		t.Errorf("ref A missing/wrong: %+v", refs)
	}
}

func TestPutUpsertLatestOnly(t *testing.T) {
	s := openTemp(t)
	if err := s.PutRawArtifact(art("p", "gdocs", "A", "h1", "references/a.md", "Old")); err != nil {
		t.Fatal(err)
	}
	// same (project, source_key, source_id) → overwrite, not a second row (0015)
	if err := s.PutRawArtifact(art("p", "gdocs", "A", "h2", "references/a.md", "New")); err != nil {
		t.Fatal(err)
	}
	refs, _ := s.ArtifactsForWindow("p", api.WindowLatest)
	if len(refs) != 1 {
		t.Fatalf("latest-only: want 1 row, got %d", len(refs))
	}
	if refs[0].Title != "New" {
		t.Errorf("want overwritten title New, got %q", refs[0].Title)
	}
}

func TestExistingDetection(t *testing.T) {
	s := openTemp(t)
	occ := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	a := art("p", "gdocs", "A", "h1", "references/a.md", "Doc A")
	a.OccurredAt = &occ
	if err := s.PutRawArtifact(a); err != nil {
		t.Fatal(err)
	}

	e, _ := s.ExistingFor("p", "gdocs")
	if !e.HasHash("h1") {
		t.Error("HasHash(h1) should be true")
	}
	if e.HasHash("nope") {
		t.Error("HasHash(nope) should be false")
	}
	if !e.Has("A") {
		t.Error("Has(A) should be true")
	}
	if e.Has("Z") {
		t.Error("Has(Z) should be false")
	}
	lt, ok := e.Latest()
	if !ok || !lt.Equal(occ) {
		t.Errorf("Latest = %v (ok=%v), want %v", lt, ok, occ)
	}
	// detection is scoped by source_key
	other, _ := s.ExistingFor("p", "other")
	if other.HasHash("h1") {
		t.Error("scoped: 'other' source must not see gdocs' hash")
	}
}

func TestCursorRoundTrip(t *testing.T) {
	s := openTemp(t)
	c, _ := s.CursorFor("p", "gd")
	if c.Get() != "" || c.Changed() {
		t.Error("fresh cursor should be empty and unchanged")
	}
	c.Set("tok1")
	if !c.Changed() {
		t.Error("cursor should report Changed after Set")
	}
	if err := s.SaveCursor("p", "gd", c.Get()); err != nil {
		t.Fatal(err)
	}
	c2, _ := s.CursorFor("p", "gd")
	if c2.Get() != "tok1" || c2.Changed() {
		t.Errorf("reloaded cursor = %q changed=%v, want tok1/false", c2.Get(), c2.Changed())
	}
}

func TestWatermarkPending(t *testing.T) {
	s := openTemp(t)
	_ = s.PutRawArtifact(art("p", "gdocs", "A", "h1", "a.md", "")) // seq 1
	_ = s.PutRawArtifact(art("p", "gdocs", "B", "h2", "b.md", "")) // seq 2

	if refs, _ := s.ArtifactsForWindow("p", api.WindowSinceLastIngestion); len(refs) != 2 {
		t.Fatalf("nothing ingested → want 2 pending, got %d", len(refs))
	}
	if seq, _ := s.LastIngested("p"); seq != 0 {
		t.Errorf("LastIngested want 0, got %d", seq)
	}

	if err := s.AdvanceIngested("p", 2); err != nil {
		t.Fatal(err)
	}
	if refs, _ := s.ArtifactsForWindow("p", api.WindowSinceLastIngestion); len(refs) != 0 {
		t.Fatalf("after ack@2 → want 0 pending, got %d", len(refs))
	}

	// change A → seq bumps to 3 → A pending again, B still ingested
	_ = s.PutRawArtifact(art("p", "gdocs", "A", "h1b", "a.md", ""))
	refs, _ := s.ArtifactsForWindow("p", api.WindowSinceLastIngestion)
	if len(refs) != 1 || refs[0].Path != "a.md" {
		t.Fatalf("after change → want 1 pending (a.md), got %d: %+v", len(refs), refs)
	}
}

func TestRecordRun(t *testing.T) {
	s := openTemp(t)
	if err := s.RecordRun(api.RunReport{ProjectID: "p", StartedAt: fetched, FinishedAt: fetched}); err != nil {
		t.Fatal(err)
	}
}
