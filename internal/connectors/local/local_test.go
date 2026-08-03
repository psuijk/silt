package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// block builds the mapping node the engine hands ParseConfig as SourceConfig.RawConfig
// (the value of a source's `config:` key). An empty string mimics an absent block.
func block(t *testing.T, s string) yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatalf("unmarshal test yaml: %v", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return yaml.Node{}
	}
	return *doc.Content[0]
}

func TestParseConfigDecodesGlob(t *testing.T) {
	got, err := Connector{}.ParseConfig(block(t, "glob: inbox/*.md\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg := got.(config); cfg.Glob != "inbox/*.md" {
		t.Fatalf("glob = %q, want inbox/*.md", cfg.Glob)
	}
}

// glob is required — an absent block is an error (unlike readai's optional folder).
func TestParseConfigRequiresGlob(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(yaml.Node{}); err == nil {
		t.Fatal("want error for missing glob, got nil")
	}
}

// A misspelled key must error, not be silently ignored.
func TestParseConfigRejectsUnknownKey(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "glab: x\n")); err == nil {
		t.Fatal("want error for unknown key, got nil")
	}
}

// A non-scalar glob is a type mismatch and must error.
func TestParseConfigRejectsNonScalarGlob(t *testing.T) {
	if _, err := (Connector{}).ParseConfig(block(t, "glob: {a: b}\n")); err == nil {
		t.Fatal("want error for non-scalar glob, got nil")
	}
}

// --- Pull ------------------------------------------------------------------

// fakeExisting reports content-hash membership for the detection check.
type fakeExisting struct{ hashes map[string]bool }

func (fakeExisting) Latest() (time.Time, bool) { return time.Time{}, false }
func (e fakeExisting) HasHash(h string) bool    { return e.hashes[h] }
func (fakeExisting) Has(string) bool            { return false }

func srcCfg(glob string) api.SourceConfig {
	return api.SourceConfig{Key: "notes", Type: sourceType, FetchParams: config{Glob: glob}}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Files matching the glob become RawContent, mapped filename→SourceID/Ext/Title/bytes.
func TestPullEmitsNewFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", "AAA")
	writeFile(t, dir, "b.md", "BBB")

	items, err := Connector{}.Pull(context.Background(), srcCfg(filepath.Join(dir, "*.md")), fakeExisting{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
	byID := map[string]api.RawContent{}
	for _, it := range items {
		byID[it.SourceID] = it
	}
	a := byID["a"]
	if a.Ext != "md" || string(a.Bytes) != "AAA" || a.Title != "a.md" || a.OccurredAt == nil {
		t.Fatalf("bad mapping for a: %+v", a)
	}
}

// A file whose content hash is already indexed is skipped (unchanged, §4.3).
func TestPullSkipsUnchanged(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", "AAA")
	writeFile(t, dir, "b.md", "BBB")
	existing := fakeExisting{hashes: map[string]bool{hashBytes([]byte("AAA")): true}}

	items, err := Connector{}.Pull(context.Background(), srcCfg(filepath.Join(dir, "*.md")), existing, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].SourceID != "b" {
		t.Fatalf("got %+v, want only b (a is unchanged)", items)
	}
}

// A glob matching nothing yields nothing (not an error).
func TestPullNoMatches(t *testing.T) {
	dir := t.TempDir()
	items, err := Connector{}.Pull(context.Background(), srcCfg(filepath.Join(dir, "*.md")), fakeExisting{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("got %d, want 0", len(items))
	}
}

// A directory matching the glob is skipped (files only).
func TestPullSkipsDirs(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "a.md", "AAA")

	items, err := Connector{}.Pull(context.Background(), srcCfg(filepath.Join(dir, "*.md")), fakeExisting{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].SourceID != "a" {
		t.Fatalf("got %+v, want only file a (dir skipped)", items)
	}
}

// Fetch params of an unexpected type is a wiring bug and must error, not panic.
func TestPullRejectsWrongParams(t *testing.T) {
	cfg := api.SourceConfig{Key: "k", Type: sourceType, FetchParams: "nope"}
	if _, err := (Connector{}).Pull(context.Background(), cfg, fakeExisting{}, nil); err == nil {
		t.Fatal("want error for wrong FetchParams type")
	}
}
