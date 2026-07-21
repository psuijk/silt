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
			name:   "default layout, revision 1",
			dest:   "transcripts",
			layout: "",
			in:     ResolveInput{SourceID: "mtg-abc", Revision: 1, Ext: "vtt", FetchedAt: fetched},
			want:   "transcripts/mtg-abc/1.vtt",
		},
		{
			name:   "semantic date + source id",
			dest:   "transcripts",
			layout: "{date:2006-01}/{source_id}.{ext}",
			in:     ResolveInput{SourceID: "mtg-abc", Revision: 1, Ext: "vtt", OccurredAt: &occ, FetchedAt: fetched},
			want:   "transcripts/2026-07/mtg-abc.vtt",
		},
		{
			name:   "date falls back to fetched when no OccurredAt",
			dest:   "",
			layout: "{date:2006-01-02}.md",
			in:     ResolveInput{SourceID: "x", Revision: 1, Ext: "md", FetchedAt: fetched},
			want:   "2026-07-20.md",
		},
		{
			name:   "title is slugified",
			dest:   "references",
			layout: "{title}.md",
			in:     ResolveInput{SourceID: "g1", Revision: 1, Title: "ACME Weekly Sync!", FetchedAt: fetched},
			want:   "references/acme-weekly-sync.md",
		},
		{
			name:   "meta is slugified",
			dest:   "references",
			layout: "{meta.author}.md",
			in:     ResolveInput{SourceID: "g1", Revision: 1, Metadata: map[string]string{"author": "Jane Doe"}, FetchedAt: fetched},
			want:   "references/jane-doe.md",
		},
		{
			name:   "revision >1 with {revision} in layout stays clean",
			dest:   "transcripts",
			layout: "", // default encodes {revision}
			in:     ResolveInput{SourceID: "mtg-abc", Revision: 2, Ext: "vtt", FetchedAt: fetched},
			want:   "transcripts/mtg-abc/2.vtt",
		},
		{
			name:   "revision >1 without {revision} gets .r{n}",
			dest:   "references",
			layout: "{title}.md",
			in:     ResolveInput{SourceID: "g1", Revision: 2, Title: "Arch Guide", FetchedAt: fetched},
			want:   "references/arch-guide.r2.md",
		},
		{
			name:   "revision 1 without {revision} stays clean",
			dest:   "references",
			layout: "{title}.md",
			in:     ResolveInput{SourceID: "g1", Revision: 1, Title: "Arch Guide", FetchedAt: fetched},
			want:   "references/arch-guide.md",
		},
		{
			name:    "source_id traversal is rejected",
			dest:    "transcripts",
			layout:  "",
			in:      ResolveInput{SourceID: "../evil", Revision: 1, Ext: "md", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "dest traversal is rejected",
			dest:    "../escape",
			layout:  "{title}.md",
			in:      ResolveInput{SourceID: "g1", Revision: 1, Title: "x", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "absolute source_id is rejected",
			dest:    "transcripts",
			layout:  "",
			in:      ResolveInput{SourceID: "/etc/passwd", Revision: 1, Ext: "md", FetchedAt: fetched},
			wantErr: true,
		},
		{
			name:    "unknown token is rejected",
			dest:    "references",
			layout:  "{bogus}.md",
			in:      ResolveInput{SourceID: "g1", Revision: 1, FetchedAt: fetched},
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
