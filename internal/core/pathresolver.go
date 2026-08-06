// Package core holds silt's engine: the run loop and the pieces it drives (path
// resolution, exec, registry wiring). It depends on internal/api (the seams) and
// is itself internal — not importable (ADR 0014).
package core

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ResolveInput is the per-artifact data a layout template may reference (§6.2).
type ResolveInput struct {
	SourceID   string
	Ext        string     // extension without the dot (e.g. "md", "vtt")
	OccurredAt *time.Time // semantic timestamp, if any
	FetchedAt  time.Time
	Title      string
	Metadata   map[string]string
}

// DefaultLayout is used when neither source nor folder sets a layout (§6.2).
const DefaultLayout = "{source_id}.{ext}"

// PathResolver expands a layout template into a path for one artifact, confined
// under a vault's raw/ root (§6.2). It is pure — no filesystem access. Directory
// creation happens at write time. Cross-source path collisions are prevented at
// config-write (source add/edit validation), not detected during a run — the run
// loop trusts a validated config (see docs/decisions).
type PathResolver struct{}

var (
	tokenRe  = regexp.MustCompile(`\{([^{}]+)\}`)
	unsafeRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`) // a run of filename-unsafe chars
)

// Resolve expands layout for one artifact under rawRoot/dest and returns the
// absolute path. layout == "" uses DefaultLayout. The result is guaranteed to stay
// under rawRoot. Latest-only: a changed item resolves to the SAME path and
// overwrites it (0015).
func (PathResolver) Resolve(rawRoot, dest, layout string, in ResolveInput) (string, error) {
	if layout == "" {
		layout = DefaultLayout
	}

	var expandErr error
	expanded := tokenRe.ReplaceAllStringFunc(layout, func(tok string) string {
		val, err := expandToken(tok[1:len(tok)-1], in) // strip { }
		if err != nil {
			expandErr = err
		}
		return val
	})
	if expandErr != nil {
		return "", expandErr
	}

	cleanDest, err := sanitizeSegment(dest)
	if err != nil {
		return "", err
	}

	full := filepath.Join(rawRoot, cleanDest, expanded)
	if err := confine(rawRoot, full); err != nil {
		return "", err
	}
	return full, nil
}

func expandToken(name string, in ResolveInput) (string, error) {
	switch {
	case name == "source_id":
		return sanitizeSegment(in.SourceID)
	case name == "ext":
		return strings.TrimPrefix(in.Ext, "."), nil
	case name == "title":
		return fileSlug(in.Title), nil
	case name == "date":
		return formatDate(in, "2006-01-02"), nil
	case strings.HasPrefix(name, "date:"):
		return formatDate(in, name[len("date:"):]), nil
	case strings.HasPrefix(name, "meta."):
		return fileSlug(in.Metadata[name[len("meta."):]]), nil
	default:
		return "", fmt.Errorf("core: unknown layout token {%s}", name)
	}
}

// formatDate uses the semantic timestamp (OccurredAt) where present, else the
// fetch time — dates are semantic, not fetch-time (§6.2).
func formatDate(in ResolveInput, layout string) string {
	t := in.FetchedAt
	if in.OccurredAt != nil {
		t = *in.OccurredAt
	}
	return t.Format(layout)
}

// fileSlug makes a human name safe as one filename/path segment: each run of
// filename-unsafe characters (spaces, punctuation) becomes a single underscore, CASE
// PRESERVED. "ACME Weekly Sync!" → "ACME_Weekly_Sync"; "Q3 Report (final)" →
// "Q3_Report_final". Used for {title} and {meta.*}.
func fileSlug(s string) string {
	return strings.Trim(unsafeRe.ReplaceAllString(strings.TrimSpace(s), "_"), "_-")
}

// sanitizeSegment rejects absolute paths and any ".." element; slashes are allowed
// (a segment may span subdirs). Slugging of title/meta happens in expandToken.
func sanitizeSegment(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if filepath.IsAbs(s) {
		return "", fmt.Errorf("core: absolute path in path segment %q", s)
	}
	if slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..") {
		return "", fmt.Errorf("core: path traversal (\"..\") in path segment %q", s)
	}
	return s, nil
}

// confine guarantees full stays under root (path-traversal backstop, §6.2).
func confine(root, full string) error {
	root = filepath.Clean(root)
	full = filepath.Clean(full)
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("core: resolved path %q escapes raw root %q", full, root)
	}
	return nil
}
