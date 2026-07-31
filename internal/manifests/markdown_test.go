package manifests

import (
	"strings"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
)

// The manifest groups by raw/ folder (headings sorted), emits the self-describing
// preamble, and renders each ref as a POINTER line (path + title + semantic date).
// Golden comparison: if a file body ever leaked in, this exact match would break.
func TestRenderGroupsByFolderWithPreamble(t *testing.T) {
	occ := time.Date(2026, 7, 14, 9, 0, 0, 0, time.UTC)
	fetched := time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)
	refs := []api.ArtifactRef{
		{SourceKey: "acme-calls", SourceType: "readai", Path: "raw/transcripts/2026-07/mtg-abc.txt", Title: "ACME weekly sync", OccurredAt: &occ, FetchedAt: fetched},
		{SourceKey: "arch-guide", SourceType: "gdoc", Path: "raw/references/architecture-guide.md", Title: "Architecture guide", FetchedAt: fetched},
	}

	out, err := Markdown{}.Render(refs, api.OutputConfig{Window: api.WindowSinceLastIngestion})
	if err != nil {
		t.Fatal(err)
	}

	want := "# silt payload\n" +
		"#\n" +
		"# These are POINTERS into the vault's raw/ tree, not content. Open each path\n" +
		"# and merge it into the wiki per the vault's CLAUDE.md. This manifest lists\n" +
		"# only what changed and where to find it — never the source text itself.\n" +
		"\n" +
		"New or changed since last ingestion (2):\n" +
		"\n" +
		"## references\n" +
		"- raw/references/architecture-guide.md — \"Architecture guide\" (2026-07-15)\n" +
		"\n" +
		"## transcripts\n" +
		"- raw/transcripts/2026-07/mtg-abc.txt — \"ACME weekly sync\" (2026-07-14)\n"

	if out != want {
		t.Fatalf("manifest mismatch:\n--- got ---\n%s\n--- want ---\n%s", out, want)
	}
}

// Zero refs still produces a valid, self-describing manifest — an explicit
// "nothing pending", not an empty string.
func TestRenderEmpty(t *testing.T) {
	out, err := Markdown{}.Render(nil, api.OutputConfig{Window: api.WindowSinceLastIngestion})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "(0):") || !strings.Contains(out, "Nothing pending.") {
		t.Fatalf("want count 0 + nothing-pending, got:\n%s", out)
	}
}

// A ref with no title drops the quoted title (path + date only).
func TestRenderOmitsEmptyTitle(t *testing.T) {
	fetched := time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)
	out, err := Markdown{}.Render([]api.ArtifactRef{{Path: "raw/notes/x.md", FetchedAt: fetched}}, api.OutputConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- raw/notes/x.md (2026-07-15)\n") {
		t.Fatalf("untitled line wrong:\n%s", out)
	}
}

// The count line reflects the window.
func TestRenderWindowHeadings(t *testing.T) {
	fetched := time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)
	ref := []api.ArtifactRef{{Path: "raw/x.md", FetchedAt: fetched}}
	cases := map[api.Window]string{
		api.WindowLatest:             "Current index",
		api.WindowAll:                "Full index",
		api.WindowSinceLastIngestion: "since last ingestion",
	}
	for w, want := range cases {
		out, err := Markdown{}.Render(ref, api.OutputConfig{Window: w})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("window %q: want %q in:\n%s", w, want, out)
		}
	}
}
