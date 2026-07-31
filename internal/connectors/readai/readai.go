// Package readai is the Read.ai connector: it pulls meeting transcripts from the
// Read.ai REST API (§4.1). Detection is date-based — new = meetings that started
// after the newest one already indexed (existing.Latest()) — so it holds no
// cursor (§4.3). It scopes to a single Read.ai folder when one is configured.
package readai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/psuijk/silt/internal/api"
	"gopkg.in/yaml.v3"
)

// sourceType is the connector's registry key (a source's `type:` in project.yml).
const sourceType = "readai"

// TokenSource yields a valid Read.ai Bearer token, refreshing as needed — the seam
// that keeps OAuth out of the connector. Token takes a context because a real impl
// refreshes over the network. The v1 impl is StaticToken; the OAuth 2.1 client
// (dynamic registration + rotating refresh) implements this same seam later, with
// no change to the connector (§ auth).
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed Bearer — the v1 token source (read from env) and the canned
// token in tests. It does NOT refresh, so a real Read.ai access token stops working
// ~10 min after issue; that's why it's a placeholder until the OAuth client lands.
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }

// config is a readai source's decoded `config:` block. Folder OPTIONALLY scopes the
// source to one Read.ai folder: set → only meetings whose `folders` contain it;
// empty → every meeting in the account. The account itself is fixed by the injected
// credential, so it is not part of config (§10 — secrets are not in project.yml).
type config struct {
	Folder string    `yaml:"folder"`
	Since  time.Time `yaml:"since"` // optional first-run floor: don't fetch meetings before this
}

// Connector implements api.Connector for Read.ai. Both dependencies are injected so
// Pull is testable offline (§18): http is faked in tests via a canned RoundTripper;
// tokens hides OAuth behind the Bearer seam. The zero value is usable for ParseConfig
// (which touches neither), so registry wiring can call Type()/ParseConfig freely.
type Connector struct {
	http   *http.Client
	tokens TokenSource
}

// New builds a Connector with its injected transport + token source. A nil client
// falls back to http.DefaultClient; pass a client with a timeout in production.
func New(client *http.Client, tokens TokenSource) Connector {
	if client == nil {
		client = http.DefaultClient
	}
	return Connector{http: client, tokens: tokens}
}

// Type is the connector's registry key.
func (Connector) Type() string { return sourceType }

// ParseConfig decodes + validates a readai `config:` block into its typed params
// (§4.1). Decoding is STRICT — an unknown key is an error, not silently ignored —
// so a typo like `foldr:` can't quietly collapse to "pull the whole account". An
// absent block is valid and means exactly that (no folder scope).
func (Connector) ParseConfig(raw yaml.Node) (any, error) {
	if raw.Kind == 0 { // no `config:` block → empty config (pull all)
		return config{}, nil
	}
	// yaml.Node.Decode has no strict-fields option, so round-trip through a Decoder
	// that does: re-marshal the block, then decode with KnownFields on.
	b, err := yaml.Marshal(&raw)
	if err != nil {
		return nil, fmt.Errorf("readai config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var cfg config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("readai config: %w", err)
	}
	return cfg, nil
}

// baseURL is the Read.ai REST API root. It is a const (not injected): tests fake the
// transport at the http.RoundTripper layer, which intercepts before any network, so
// they can assert the exact URL/query the connector builds without overriding it.
const baseURL = "https://api.read.ai"

var _ api.Connector = Connector{} // compile-time proof Connector satisfies the seam

// Pull returns the meetings that are new for this source since the last run (§4.1).
// Detection is date-based (§4.3): everything that STARTED after the newest meeting
// already indexed (existing.Latest()) — a server-side start_time_ms.gt filter — so
// no cursor is persisted (the index is the bookmark; the Cursor param is ignored).
// The Read.ai list is newest-first and cursor-paginated; we walk every page.
func (c Connector) Pull(ctx context.Context, cfg api.SourceConfig, existing api.Existing, _ api.Cursor) ([]api.RawContent, error) {
	params, ok := cfg.FetchParams.(config)
	if !ok {
		return nil, fmt.Errorf("readai: unexpected fetch params %T (want config)", cfg.FetchParams)
	}
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("readai: token: %w", err)
	}

	// Base query, carried across pages: transcripts inline, max page size (10), and
	// the date filter when we already hold something for this source.
	q := url.Values{}
	q.Set("limit", "10")
	q.Add("expand[]", "transcript")
	// Date floor. After the first run the watermark (Latest) drives detection with a
	// strict `.gt`. On the FIRST run (no watermark) an optional `since` bounds how far
	// back to fetch — the ONLY server-side narrowing Read.ai offers (there is no folder
	// filter), so without it the first run scans the entire account and can outlive a
	// static token. Latest wins once it exists (it is always >= since).
	if latest, ok := existing.Latest(); ok {
		q.Set("start_time_ms.gt", strconv.FormatInt(latest.UnixMilli(), 10))
	} else if !params.Since.IsZero() {
		q.Set("start_time_ms.gte", strconv.FormatInt(params.Since.UnixMilli(), 10))
	}

	var out []api.RawContent
	for {
		page, err := c.fetchPage(ctx, token, q)
		if err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			if rc, keep := m.toRawContent(params.Folder); keep {
				out = append(out, rc)
			}
		}
		// Stop at the last page; the empty-data guard prevents a spin if the API ever
		// reports has_more with nothing to advance the cursor past.
		if !page.HasMore || len(page.Data) == 0 {
			return out, nil
		}
		// Cursor-based pagination: continue after the last meeting on this page.
		q.Set("cursor", page.Data[len(page.Data)-1].ID)
	}
}

// fetchPage does one authenticated GET /v1/meetings and decodes the list envelope.
func (c Connector) fetchPage(ctx context.Context, token string, q url.Values) (listResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/meetings?"+q.Encode(), nil)
	if err != nil {
		return listResponse{}, fmt.Errorf("readai: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return listResponse{}, fmt.Errorf("readai: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512)) // a snippet for diagnostics
		return listResponse{}, fmt.Errorf("readai: GET /v1/meetings: %s: %s", resp.Status, bytes.TrimSpace(body))
	}
	var lr listResponse
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return listResponse{}, fmt.Errorf("readai: decode: %w", err)
	}
	return lr, nil
}

// listResponse is the GET /v1/meetings envelope: a cursor-paginated page of meetings.
type listResponse struct {
	HasMore bool      `json:"has_more"`
	Data    []meeting `json:"data"`
}

// meeting is the subset of a Read.ai meeting object this connector consumes. transcript
// is populated only because we request expand[]=transcript; end_time_ms is null while a
// meeting is still active.
type meeting struct {
	ID          string      `json:"id"`
	StartTimeMS int64       `json:"start_time_ms"`
	EndTimeMS   *int64      `json:"end_time_ms"`
	Title       string      `json:"title"`
	Platform    string      `json:"platform"`
	Folders     []string    `json:"folders"`
	Transcript  *transcript `json:"transcript"`
}

// transcript is the expanded transcript; we take its ready-rendered plaintext (the
// per-turn structure is left on the floor — v1 writes text as the raw/ file).
type transcript struct {
	Text string `json:"text"`
}

// toRawContent maps a meeting to its RawContent and reports whether to keep it. It
// drops, in order: still-active meetings (partial transcript — and indexing one would
// advance the date watermark past a meeting whose finished transcript would then never
// be re-pulled); meetings outside the configured folder; and meetings with no
// transcript text (nothing to ingest).
func (m meeting) toRawContent(folder string) (api.RawContent, bool) {
	if m.EndTimeMS == nil {
		return api.RawContent{}, false
	}
	if folder != "" && !slices.Contains(m.Folders, folder) {
		return api.RawContent{}, false
	}
	if m.Transcript == nil || m.Transcript.Text == "" {
		return api.RawContent{}, false
	}
	occurred := time.UnixMilli(m.StartTimeMS).UTC()
	return api.RawContent{
		SourceID:   m.ID,
		MIME:       "text/plain",
		Ext:        "txt",
		Bytes:      []byte(m.Transcript.Text),
		Title:      m.Title,
		OccurredAt: &occurred,
		Metadata:   map[string]string{"platform": m.Platform},
	}, true
}
