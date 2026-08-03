// Package local is the local-files connector: it ingests files matching a glob from
// disk into a vault's raw/ tree (§4.1). Detection is content-hash based (§4.3) — a
// file is new/changed when its bytes aren't already indexed — so it holds no cursor.
// The bytes are COPIED into raw/ (never symlinked; ADR 0020).
package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// sourceType is the connector's registry key (a source's `type:` in project.yml).
const sourceType = "local"

// config is a local source's decoded `config:` block. Glob selects the files to
// ingest (filepath.Glob syntax, absolute in v1); it is required — a local source
// with nothing to match is meaningless.
type config struct {
	Glob string `yaml:"glob"`
}

// Connector implements api.Connector for local files. It has no injected dependencies:
// it reads the filesystem directly (its "fetch"), the way readai reads over HTTP.
type Connector struct{}

// Type is the connector's registry key.
func (Connector) Type() string { return sourceType }

// ParseConfig decodes + validates a local `config:` block into its typed params (§4.1).
// Decoding is STRICT — an unknown key errors, not silently ignored — and `glob` is
// required.
func (Connector) ParseConfig(raw yaml.Node) (any, error) {
	var cfg config
	if raw.Kind != 0 { // a present block: decode it strictly
		b, err := yaml.Marshal(&raw)
		if err != nil {
			return nil, fmt.Errorf("local config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("local config: %w", err)
		}
	}
	if cfg.Glob == "" {
		return nil, fmt.Errorf("local config: `glob` is required")
	}
	return cfg, nil
}

var _ api.Connector = Connector{} // compile-time proof Connector satisfies the seam

// Pull returns the files matching the glob whose CONTENT isn't already indexed
// (§4.3 content-hash): read each match, hash it, and skip it if existing.HasHash is
// already true (unchanged). No cursor — the index is the bookmark. The bytes are
// returned verbatim; the engine copies them into raw/ (ADR 0020). The Cursor param
// is ignored.
func (Connector) Pull(_ context.Context, cfg api.SourceConfig, existing api.Existing, _ api.Cursor) ([]api.RawContent, error) {
	params, ok := cfg.FetchParams.(config)
	if !ok {
		return nil, fmt.Errorf("local: unexpected fetch params %T (want config)", cfg.FetchParams)
	}
	matches, err := filepath.Glob(params.Glob)
	if err != nil {
		return nil, fmt.Errorf("local: bad glob %q: %w", params.Glob, err)
	}

	var out []api.RawContent
	for _, path := range matches {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("local: stat %s: %w", path, err)
		}
		if info.IsDir() {
			continue // a glob can match directories; ingest files only
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("local: read %s: %w", path, err)
		}
		if existing.HasHash(hashBytes(data)) {
			continue // this exact content is already indexed → unchanged
		}

		base := filepath.Base(path)
		ext := filepath.Ext(base) // includes the dot, e.g. ".md"
		occurred := info.ModTime().UTC()
		out = append(out, api.RawContent{
			// SourceID = basename sans ext so {source_id}.{ext} reproduces the filename.
			// KNOWN LIMITATION: two matches sharing a basename but differing in extension
			// (a.md vs a.txt) collide on source_id; fine for typical single-extension globs.
			SourceID:   strings.TrimSuffix(base, ext),
			MIME:       mime.TypeByExtension(ext),
			Ext:        strings.TrimPrefix(ext, "."),
			Bytes:      data,
			Title:      base,
			OccurredAt: &occurred,
		})
	}
	return out, nil
}

// hashBytes is the source content hash used for content-hash detection (§4.3) — it
// must match the engine's own hash of the pre-transform bytes.
func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
