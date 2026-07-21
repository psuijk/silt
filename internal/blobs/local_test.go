package blobs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteReadRoundTrip(t *testing.T) {
	var b Local
	// nested parent that does not exist yet — Write must MkdirAll it
	p := filepath.Join(t.TempDir(), "references", "arch-guide.md")
	want := []byte("hello silt")

	if err := b.Write(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := b.Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("Read = %q, want %q", got, want)
	}
}

func TestWriteOverwriteLatestOnly(t *testing.T) {
	var b Local
	p := filepath.Join(t.TempDir(), "doc.md")

	if err := b.Write(p, []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := b.Write(p, []byte("v2")); err != nil {
		t.Fatal(err)
	}
	got, err := b.Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "v2" {
		t.Errorf("after overwrite Read = %q, want %q", got, "v2")
	}
}

func TestWriteLeavesNoTempFiles(t *testing.T) {
	var b Local
	dir := t.TempDir()
	if err := b.Write(filepath.Join(dir, "doc.md"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "doc.md" {
		t.Errorf("want only doc.md, got %v", names(entries))
	}
}

func TestReadMissing(t *testing.T) {
	var b Local
	if _, err := b.Read(filepath.Join(t.TempDir(), "nope.md")); err == nil {
		t.Error("want error reading a missing file, got nil")
	}
}

func names(entries []os.DirEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out
}
