// Package blobs provides file-content storage behind the api.Blobs seam (§6.3).
// The v1 implementation is local disk with atomic writes; embedding swaps in
// object storage (0013). Nothing outside this package touches the filesystem for
// blob content.
package blobs

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/psuijk/silt/internal/api"
)

// Local is the local-disk api.Blobs implementation.
type Local struct{}

var _ api.Blobs = Local{}

// Write creates path's parent directory and writes data atomically (temp file +
// rename), so a crash or concurrent read never sees a partial file. A latest-only
// overwrite (0015) is just a rename over the existing file.
func (Local) Write(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("blobs: mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".silt-*.tmp")
	if err != nil {
		return fmt.Errorf("blobs: create temp in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("blobs: write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("blobs: close temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("blobs: rename into place %s: %w", path, err)
	}
	return nil
}

// Read returns the content at path.
func (Local) Read(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("blobs: read %s: %w", path, err)
	}
	return data, nil
}
