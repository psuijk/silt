// Package manifests renders the payload: a self-describing manifest of POINTERS into
// a vault's raw/ tree (§4.4, 0008). A writer works only from ArtifactRefs (index
// rows) — it never sees file content, so it structurally cannot inline a body.
package manifests

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/psuijk/silt/internal/api"
)

const name = "markdown_manifest"

// Markdown is the built-in markdown_manifest writer (0008): a self-describing
// preamble plus a pointer list grouped by raw/ folder.
//
// INPUT CONTRACT: each ref.Path must be VAULT-RELATIVE with forward slashes, e.g.
// "raw/transcripts/2026-07/x.txt". The compose layer converts the index's absolute
// paths before calling Render, so this stays pure string formatting.
type Markdown struct{}

var _ api.ManifestWriter = Markdown{}

// Name is the registry key.
func (Markdown) Name() string { return name }

// Render returns the full payload text: preamble + count + a pointer list grouped by
// raw/ folder (headings sorted; within a folder the refs keep the caller's order,
// which the store already sorts by time). refs carry no content, so nothing here can
// leak a file body.
func (Markdown) Render(refs []api.ArtifactRef, cfg api.OutputConfig) (string, error) {
	var b strings.Builder
	b.WriteString(preamble(cfg.Window, len(refs)))
	if len(refs) == 0 {
		b.WriteString("\nNothing pending.\n")
		return b.String(), nil
	}

	groups := map[string][]api.ArtifactRef{}
	for _, r := range refs {
		f := folderOf(r.Path)
		groups[f] = append(groups[f], r)
	}
	headings := make([]string, 0, len(groups))
	for h := range groups {
		headings = append(headings, h)
	}
	slices.Sort(headings)

	for _, h := range headings {
		fmt.Fprintf(&b, "\n## %s\n", h)
		for _, r := range groups[h] {
			b.WriteString(line(r))
		}
	}
	return b.String(), nil
}

// preamble is the "how to read this" header (0008) plus a window-specific count line.
func preamble(w api.Window, n int) string {
	var count string
	switch w {
	case api.WindowLatest:
		count = fmt.Sprintf("Current index — latest of each source (%d):", n)
	case api.WindowAll:
		count = fmt.Sprintf("Full index — all revisions (%d):", n)
	default: // since_last_ingestion (or unset)
		count = fmt.Sprintf("New or changed since last ingestion (%d):", n)
	}
	return "# silt payload\n" +
		"#\n" +
		"# These are POINTERS into the vault's raw/ tree, not content. Open each path\n" +
		"# and merge it into the wiki per the vault's CLAUDE.md. This manifest lists\n" +
		"# only what changed and where to find it — never the source text itself.\n" +
		"\n" + count + "\n"
}

// line renders one pointer: path, optional title, and the semantic date (OccurredAt
// where present, else FetchedAt).
func line(r api.ArtifactRef) string {
	when := r.FetchedAt
	if r.OccurredAt != nil {
		when = *r.OccurredAt
	}
	date := when.Format("2006-01-02")
	if r.Title != "" {
		return fmt.Sprintf("- %s — %q (%s)\n", r.Path, r.Title, date)
	}
	return fmt.Sprintf("- %s (%s)\n", r.Path, date)
}

// folderOf returns the raw/ subfolder a vault-relative path sits under — the first
// segment beneath raw/ ("raw/transcripts/2026-07/x.txt" -> "transcripts"); a file
// directly under raw/ groups under "raw/". Heuristic: layout subdirs (e.g. a date)
// stay inside their top folder rather than splitting it; precise dest grouping would
// need the source's Dest carried on the index.
func folderOf(relPath string) string {
	p := strings.TrimPrefix(path.Clean(relPath), "raw/")
	if i := strings.IndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return "raw/"
}
