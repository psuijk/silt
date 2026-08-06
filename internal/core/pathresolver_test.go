package core

import (
	"path/filepath"
	"testing"
	"time"
)

func TestResolve(t *testing.T) {
	var r PathResolver
	root := filepath.Join(string(filepath.Separator)+"vault", "raw") // /vault/raw
	occ := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)
	fetched := time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		dest    string
		layout  string
		in      ResolveInput
		want    string // relative to root
		wantErr bool
	}{
		{
			name:   "default layout",
			dest:   "transcripts",
			layout: "",
			in:     ResolveInput{SourceID: "mtg-abc", Ext: "vtt", FetchedAt: fetched},
			want:   "transcripts/mtg-abc.vtt",
		},
		{
			name:   "semantic date + source id",
			dest:   "transcripts",
			layout: "{date:2006-01}/{source_id}.{ext}",
			in:     ResolveInput{SourceID: "mtg-abc", Ext: "vtt", OccurredAt: &occ, FetchedAt: fetched},
			want:   "transcripts/2026-07/mtg-abc.vtt",
		},
		{
			name:   "date falls back to fetched when no OccurredAt",
			dest:   "",
			layout: "{date:2006-01-02}.md",
			in:     ResolveInput{SourceID: "x", Ext: "md", FetchedAt: fetched},
			want:   "2026-07-20.md",
		},
		{
			name:   "title is filename-slugged (case preserved, spaces to _, specials dropped)",
			dest:   "references",
			layout: "{title}.md",
			in:     ResolveInput{SourceID: "g1", Title: "ACME Weekly Sync!", FetchedAt: fetched},
			want:   "references/ACME_Weekly_Sync.md",
		},
		{
			name:   "meta is filename-slugged",
			dest:   "references",
			layout: "{meta.author}.md",
			in:     ResolveInput{SourceID: "g1", Metadata: map[string]string{"author": "Jane Doe"}, FetchedAt: fetched},
			want:   "references/Jane_Doe.md",
		},
		{
			name:    "source_id traversal is rejected",
			dest:    "transcripts",
			layout:  "",
			in:      ResolveInput{SourceID: "../evil", Ext: "md", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "dest traversal is rejected",
			dest:    "../escape",
			layout:  "{title}.md",
			in:      ResolveInput{SourceID: "g1", Title: "x", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "absolute source_id is rejected",
			dest:    "transcripts",
			layout:  "",
			in:      ResolveInput{SourceID: "/etc/passwd", Ext: "md", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "unknown token is rejected",
			dest:    "references",
			layout:  "{bogus}.md",
			in:      ResolveInput{SourceID: "g1", FetchedAt: fetched},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := r.Resolve(root, tt.dest, tt.layout, tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got path %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := filepath.Join(root, tt.want)
			if got != want {
				t.Errorf("Resolve = %q, want %q", got, want)
			}
		})
	}
}

// TestResolveLatestOnly: a changed item (same source_id, later fetch) resolves to
// the SAME path, so the new version overwrites the old — no revisions (0015).
func TestResolveLatestOnly(t *testing.T) {
	var r PathResolver
	root := filepath.Join(string(filepath.Separator)+"vault", "raw")
	v1 := ResolveInput{SourceID: "arch-guide", Title: "Arch Guide", FetchedAt: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)}
	v2 := ResolveInput{SourceID: "arch-guide", Title: "Arch Guide", FetchedAt: time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)}

	p1, err := r.Resolve(root, "references", "{title}.md", v1)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := r.Resolve(root, "references", "{title}.md", v2)
	if err != nil {
		t.Fatal(err)
	}
	if p1 != p2 {
		t.Errorf("latest-only: want same path for both versions, got %q and %q", p1, p2)
	}
}
