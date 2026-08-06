// Package gdoc is the Google Drive file connector: it pulls a single Drive file by id
// into a vault's raw/ tree (§4.1). A native Google Doc is EXPORTED to markdown; an
// uploaded file (a .docx, PDF, …) is DOWNLOADED as-is (its bytes are the raw form, to be
// converted by a transform if desired). Other native Workspace types (Sheets, Slides)
// are out of scope. Detection is change-token style (§4.3): the file's Drive `version`
// is stored in the cursor and it is re-pulled only when that changes.
package gdoc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/oauth"
	"gopkg.in/yaml.v3"
)

// sourceType is the connector's registry key (a source's `type:` in project.yml).
const sourceType = "gdoc"

// Drive API surface. driveBaseURL is a const (not injected): tests fake the transport
// at the http.RoundTripper layer, which intercepts before any network. docsMIME is the
// Workspace type a real Google Doc reports — anything else (a Sheet, an uploaded PDF)
// belongs to a different connector, so Pull rejects it. exportMIME is what we ask Drive
// to render the doc as; Google Docs supports markdown export.
const (
	driveBaseURL       = "https://www.googleapis.com/drive/v3"
	docsMIME           = "application/vnd.google-apps.document" // native Google Doc
	googleNativePrefix = "application/vnd.google-apps."         // any native Workspace type
	exportMIME         = "text/markdown"
)

// config is a gdoc source's decoded `config:` block. DocID is the Google Doc's Drive
// file id — one doc per source (one-to-one). Required.
type config struct {
	DocID string `yaml:"doc_id"`
}

// Connector implements api.Connector for Google Docs. Both dependencies are injected so
// Pull is testable offline (§18): http is faked via a canned RoundTripper; tokens hides
// OAuth behind the Bearer seam. The zero value is usable for Type()/ParseConfig (which
// touch neither), so registry wiring can call them freely.
type Connector struct {
	http   *http.Client
	tokens oauth.TokenSource
}

// New builds a Connector with its injected transport + token source. A nil client falls
// back to http.DefaultClient; pass a client with a timeout in production.
func New(client *http.Client, tokens oauth.TokenSource) Connector {
	if client == nil {
		client = http.DefaultClient
	}
	return Connector{http: client, tokens: tokens}
}

var _ api.Connector = Connector{} // compile-time proof Connector satisfies the seam

// Type is the connector's registry key.
func (Connector) Type() string { return sourceType }

// ParseConfig decodes + validates a gdoc `config:` block into its typed params (§4.1).
// Decoding is STRICT — an unknown key errors — and `doc_id` is required.
func (Connector) ParseConfig(raw yaml.Node) (any, error) {
	var cfg config
	if raw.Kind != 0 { // a present block: decode it strictly
		b, err := yaml.Marshal(&raw)
		if err != nil {
			return nil, fmt.Errorf("gdoc config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("gdoc config: %w", err)
		}
	}
	cfg.DocID = extractDocID(cfg.DocID) // accept a pasted URL or a raw id
	if cfg.DocID == "" {
		return nil, fmt.Errorf("gdoc config: `doc_id` is required (a Google Doc/Drive link or its id)")
	}
	return cfg, nil
}

// extractDocID pulls the file id out of a pasted Google URL, or returns the value as-is
// if it's already a bare id. Both docs.google.com/document/d/<id>/edit and
// drive.google.com/file/d/<id>/view put the id right after "/d/".
func extractDocID(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "/d/"); i >= 0 {
		rest := s[i+len("/d/"):]
		// the id ends at the next path/query/fragment delimiter
		for _, sep := range []string{"/", "?", "#"} {
			rest, _, _ = strings.Cut(rest, sep)
		}
		return rest
	}
	return s
}

// Pull re-fetches the file only when Drive reports a new `version` (§4.3, change-token
// detection). It:
//   - reads the file's metadata (version + name + modifiedTime + mimeType);
//   - if the version equals the cursor → nothing changed, return nothing and leave the
//     cursor untouched (the engine won't re-save it);
//   - otherwise fetch by type — a native Google Doc is exported to markdown, an uploaded
//     file (docx/pdf/…) is downloaded as-is, other native Workspace types error — emit
//     one RawContent, and stage the new version on the cursor (persisted only after the
//     file is written, §8.1).
//
// existing is unused: unlike date/hash connectors, gdoc's "what's new" is the Drive
// version alone, carried entirely by the cursor.
func (c Connector) Pull(ctx context.Context, cfg api.SourceConfig, _ api.Existing, cursor api.Cursor) ([]api.RawContent, error) {
	params, ok := cfg.FetchParams.(config)
	if !ok {
		return nil, fmt.Errorf("gdoc: unexpected fetch params %T (want config)", cfg.FetchParams)
	}

	meta, err := c.fetchMeta(ctx, params.DocID)
	if err != nil {
		return nil, err
	}

	// Change-token check first (applies to both fetch paths): same version as last run
	// → nothing to do. Leave the cursor unchanged so the engine skips the no-op save.
	if meta.Version != "" && meta.Version == cursor.Get() {
		return nil, nil
	}

	rc := api.RawContent{SourceID: params.DocID, Title: meta.Name} // one file per source
	switch {
	case meta.MimeType == docsMIME: // native Google Doc → export to markdown
		body, err := c.export(ctx, params.DocID)
		if err != nil {
			return nil, err
		}
		rc.MIME, rc.Ext, rc.Bytes = exportMIME, "md", body
	case strings.HasPrefix(meta.MimeType, googleNativePrefix): // Sheet/Slides/etc.
		// Other native Workspace types need type-specific export (CSV, PDF, …), which is
		// out of scope here — surface a clear error instead of a wrong download.
		return nil, fmt.Errorf("gdoc: %s is a %q (a Google Workspace file); only Google Docs are exported", params.DocID, meta.MimeType)
	default: // uploaded/binary file (docx, pdf, …) → download the raw bytes as-is
		body, err := c.download(ctx, params.DocID)
		if err != nil {
			return nil, err
		}
		rc.MIME, rc.Ext, rc.Bytes = meta.MimeType, fileExt(meta.Name, meta.MimeType), body
		// The Drive name carries the file extension (e.g. "SOW.docx"); drop it so the
		// title (and any {title}-based filename) isn't "SOW.docx.md".
		rc.Title = strings.TrimSuffix(meta.Name, filepath.Ext(meta.Name))
	}
	if t, err := time.Parse(time.RFC3339, meta.ModifiedTime); err == nil {
		rc.OccurredAt = &t
	}

	cursor.Set(meta.Version)
	return []api.RawContent{rc}, nil
}

// fileMeta is the subset of a Drive file resource this connector reads. Version is a
// monotonically increasing counter Drive bumps on every change — the change token.
type fileMeta struct {
	Version      string `json:"version"`
	Name         string `json:"name"`
	ModifiedTime string `json:"modifiedTime"` // RFC 3339
	MimeType     string `json:"mimeType"`
}

// fetchMeta does files.get for just the fields detection needs.
func (c Connector) fetchMeta(ctx context.Context, docID string) (fileMeta, error) {
	q := url.Values{}
	q.Set("fields", "version,name,modifiedTime,mimeType")
	resp, err := c.authGet(ctx, driveBaseURL+"/files/"+url.PathEscape(docID)+"?"+q.Encode(), "files.get")
	if err != nil {
		return fileMeta{}, err
	}
	defer resp.Body.Close()
	var m fileMeta
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return fileMeta{}, fmt.Errorf("gdoc: decode metadata: %w", err)
	}
	return m, nil
}

// export does files.export, rendering a native Google Doc to markdown bytes.
func (c Connector) export(ctx context.Context, docID string) ([]byte, error) {
	q := url.Values{}
	q.Set("mimeType", exportMIME)
	resp, err := c.authGet(ctx, driveBaseURL+"/files/"+url.PathEscape(docID)+"/export?"+q.Encode(), "files.export")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gdoc: read export: %w", err)
	}
	return body, nil
}

// download does files.get?alt=media, returning an uploaded file's raw bytes. v1 has no
// size cap (Drive export/download is bounded by the account); a huge file just uses more
// memory for one pull.
func (c Connector) download(ctx context.Context, docID string) ([]byte, error) {
	q := url.Values{}
	q.Set("alt", "media")
	resp, err := c.authGet(ctx, driveBaseURL+"/files/"+url.PathEscape(docID)+"?"+q.Encode(), "files.get media")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gdoc: read download: %w", err)
	}
	return body, nil
}

// fileExt picks the raw/ file extension for a downloaded file: the file name's own
// extension when present (Drive keeps it for uploads, e.g. "SOW.docx"), else a mapping
// from a few common mime types, else "bin".
func fileExt(name, mimeType string) string {
	if e := strings.TrimPrefix(filepath.Ext(name), "."); e != "" {
		return strings.ToLower(e)
	}
	switch mimeType {
	case "application/pdf":
		return "pdf"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return "docx"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return "xlsx"
	case "text/plain":
		return "txt"
	default:
		return "bin"
	}
}

// authGet fetches a fresh Bearer and does one authorized GET, returning the response on
// 200 (caller closes Body) or a diagnostic error otherwise. op labels errors by call.
func (c Connector) authGet(ctx context.Context, rawurl, op string) (*http.Response, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("gdoc: token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, fmt.Errorf("gdoc: build %s request: %w", op, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gdoc: %s: %w", op, err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512)) // a snippet for diagnostics
		resp.Body.Close()
		return nil, fmt.Errorf("gdoc: %s: %s: %s", op, resp.Status, bytes.TrimSpace(b))
	}
	return resp, nil
}
