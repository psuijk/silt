// Package core holds silt's engine: the run loop and the pieces it drives (path
// resolution, exec, registry wiring). It depends on internal/api (the seams) and
// is itself internal — not importable (ADR 0014).
package core

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ResolveInput is the per-artifact data a layout template may reference (§6.2).
type ResolveInput struct {
	SourceID   string
	Revision   int
	Ext        string     // extension without the dot (e.g. "md", "vtt")
	OccurredAt *time.Time // semantic timestamp, if any
	FetchedAt  time.Time
	Title      string
	Metadata   map[string]string
}

// DefaultLayout is used when neither source nor folder sets a layout (§6.2). It is
// immutability-safe: {revision} means a new revision gets its own path.
const DefaultLayout = "{source_id}/{revision}.{ext}"

// PathResolver expands a layout template into a path for one artifact, confined
// under a vault's raw/ root (§6.2). It is pure — no filesystem access. Directory
// creation and the differing-hash collision check happen at write time.
type PathResolver struct{}

var (
	tokenRe = regexp.MustCompile(`\{([^{}]+)\}`)
	slugRe  = regexp.MustCompile(`[^a-z0-9]+`)
)

// Resolve expands layout for one artifact under rawRoot/dest and returns the
// absolute path. layout == "" uses DefaultLayout. For revision > 1, if the layout
// does not encode {revision}, ".r{n}" is inserted before the extension so a new
// revision never lands on an earlier one's path (immutability, §6.2). The result
// is guaranteed to stay under rawRoot.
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

	// Immutability: revision >1 without {revision} in the template gets a .r{n}
	// suffix, so it can never overwrite revision 1's clean path.
	if in.Revision > 1 && !strings.Contains(layout, "{revision}") {
		expanded = insertRevisionSuffix(expanded, in.Revision)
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
	case name == "revision":
		return strconv.Itoa(in.Revision), nil
	case name == "ext":
		return strings.TrimPrefix(in.Ext, "."), nil
	case name == "title":
		return slugify(in.Title), nil
	case name == "date":
		return formatDate(in, "2006-01-02"), nil
	case strings.HasPrefix(name, "date:"):
		return formatDate(in, name[len("date:"):]), nil
	case strings.HasPrefix(name, "meta."):
		return slugify(in.Metadata[name[len("meta."):]]), nil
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

func slugify(s string) string {
	s = slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	return strings.Trim(s, "-")
}

func insertRevisionSuffix(path string, rev int) string {
	ext := filepath.Ext(path) // ".md", or "" if none — only the final element
	return fmt.Sprintf("%s.r%d%s", strings.TrimSuffix(path, ext), rev, ext)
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
	for _, part := range strings.Split(filepath.ToSlash(s), "/") {
		if part == ".." {
			return "", fmt.Errorf("core: path traversal (\"..\") in path segment %q", s)
		}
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
