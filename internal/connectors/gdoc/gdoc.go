// Package gdoc is the Google Docs connector: it exports a Google Doc as markdown into
// a vault's raw/ tree (§4.1). Detection is change-token style (§4.3): the doc's Drive
// `version` is stored in the cursor and the doc is re-exported only when it changes —
// the first connector that actually uses the cursor store.
package gdoc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	driveBaseURL = "https://www.googleapis.com/drive/v3"
	docsMIME     = "application/vnd.google-apps.document"
	exportMIME   = "text/markdown"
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
	if cfg.DocID == "" {
		return nil, fmt.Errorf("gdoc config: `doc_id` is required")
	}
	return cfg, nil
}

// Pull re-exports the doc only when Drive reports a new `version` (§4.3, change-token
// detection). It:
//   - reads the doc's metadata (version + name + modifiedTime + mimeType);
//   - rejects a non-Doc file (a Sheet/Slide/upload belongs to another connector);
//   - if the version equals the cursor → nothing changed, return nothing and leave the
//     cursor untouched (the engine won't re-save it);
//   - otherwise export the doc as markdown, emit one RawContent, and stage the new
//     version on the cursor (the engine persists it only after the file is written, §8.1).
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
	if meta.MimeType != docsMIME {
		return nil, fmt.Errorf("gdoc: %s is a %q, not a Google Doc — use the connector for that type", params.DocID, meta.MimeType)
	}

	// Change-token check: same version as last run → nothing to do. Leave the cursor
	// unchanged so the engine skips the (no-op) save.
	if meta.Version != "" && meta.Version == cursor.Get() {
		return nil, nil
	}

	body, err := c.export(ctx, params.DocID)
	if err != nil {
		return nil, err
	}

	rc := api.RawContent{
		SourceID: params.DocID, // stable: one doc per source
		MIME:     exportMIME,
		Ext:      "md",
		Bytes:    body,
		Title:    meta.Name,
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

// export does files.export, rendering the doc to markdown bytes.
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
