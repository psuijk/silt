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
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/psuijk/silt/internal/api"
	"github.com/psuijk/silt/internal/oauth"
	"gopkg.in/yaml.v3"
)

// sourceType is the connector's registry key (a source's `type:` in project.yml).
const sourceType = "readai"

// config is a readai source's decoded `config:` block. Folder OPTIONALLY scopes the
// source to one Read.ai folder: set → only meetings whose `folders` contain it;
// empty → every meeting in the account. The account itself is fixed by the injected
// credential, so it is not part of config (§10 — secrets are not in project.yml).
type config struct {
	Folder string    // scope to one Read.ai folder (empty = whole account)
	Since  time.Time // optional backfill floor: don't fetch meetings before this
}

// rawConfig is the on-YAML shape. Since is decoded as a STRING, not time.Time, because
// YAML's native timestamp decode rejects a date-only "2006-01-02" (and the UI sends
// exactly that); we parse it ourselves in ParseConfig.
type rawConfig struct {
	Folder string `yaml:"folder"`
	Since  string `yaml:"since"`
}

// Connector implements api.Connector for Read.ai. Both dependencies are injected so
// Pull is testable offline (§18): http is faked in tests via a canned RoundTripper;
// tokens hides OAuth behind the Bearer seam. The zero value is usable for ParseConfig
// (which touches neither), so registry wiring can call Type()/ParseConfig freely.
type Connector struct {
	http   *http.Client
	tokens oauth.TokenSource
	now    func() time.Time // injectable clock (nil = time.Now); set in tests for deterministic windows
}

// New builds a Connector with its injected transport + token source. A nil client
// falls back to http.DefaultClient; pass a client with a timeout in production.
func New(client *http.Client, tokens oauth.TokenSource) Connector {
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
	var rc rawConfig
	if raw.Kind != 0 {
		// yaml.Node.Decode has no strict-fields option, so round-trip through a Decoder
		// that does: re-marshal the block, then decode with KnownFields on.
		b, err := yaml.Marshal(&raw)
		if err != nil {
			return nil, fmt.Errorf("readai config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&rc); err != nil {
			return nil, fmt.Errorf("readai config: %w", err)
		}
	}
	since, err := parseSince(rc.Since)
	if err != nil {
		return nil, fmt.Errorf("readai config: %w", err)
	}
	return config{Folder: rc.Folder, Since: since}, nil
}

// parseSince accepts a date-only "2006-01-02" (what the UI sends) or a full RFC 3339
// timestamp; empty means no floor.
func parseSince(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("`since` must be YYYY-MM-DD or RFC3339, got %q", s)
}

// baseURL is the Read.ai REST API root. It is a const (not injected): tests fake the
// transport at the http.RoundTripper layer, which intercepts before any network, so
// they can assert the exact URL/query the connector builds without overriding it.
const baseURL = "https://api.read.ai"

var _ api.Connector = Connector{} // compile-time proof Connector satisfies the seam

// backfillWindow (Δ) is one ascending backfill step (0019). With per-page token
// refresh the window bounds fetch time, not token life — it is the checkpoint /
// buffering granularity, so a coarse 30 days keeps window count low.
const backfillWindow = 30 * 24 * time.Hour

// cursor encodings (0019): the opaque per-source cursor carries the backfill state.
const (
	cursorBackfillPrefix = "bf:"   // "bf:<ms>"   → backfilling; next window starts at <ms>
	cursorLivePrefix     = "live:" // "live:<ms>" → caught up; <ms> is the steady-state floor
)

// Pull returns one unit of new content and advances the cursor (§4.1, 0019). Its mode
// is driven by the cursor:
//   - FRESH ("")      → begin: `since` present → backfill from it; else no history
//     (floor at now, straight to live).
//   - BACKFILL        → fetch ONE ascending window [frontier, frontier+Δ); advance the
//     cursor to the next window, or flip to `live` on catch-up. The engine loops Pull
//     (0019), writing + saving the cursor per window, so a big history load is
//     incremental and resumable.
//   - LIVE            → steady-state: index-derived `.gt Latest()`; the cursor's floor
//     only guards the still-empty index from an unbounded scan. Cursor unchanged.
//
// The Read.ai list is newest-first and page-cursor-paginated within a query; fetchAll
// walks every page.
func (c Connector) Pull(ctx context.Context, cfg api.SourceConfig, existing api.Existing, cursor api.Cursor) ([]api.RawContent, error) {
	params, ok := cfg.FetchParams.(config)
	if !ok {
		return nil, fmt.Errorf("readai: unexpected fetch params %T (want config)", cfg.FetchParams)
	}
	now := c.clock()

	q := url.Values{}
	q.Set("limit", "10")
	q.Add("expand[]", "transcript")

	mode, marker := parseCursor(cursor.Get())

	// FRESH: pick a starting point.
	if mode == modeFresh {
		if !params.Since.IsZero() && params.Since.Before(now) {
			mode, marker = modeBackfill, params.Since // backfill history from `since`
		} else {
			mode, marker = modeLive, now // no history wanted → floor at now
			cursor.Set(liveCursor(now))  // record it so we don't rescan next run
		}
	}

	// LIVE (steady-state): the index is the bookmark; the floor only matters until the
	// first item is indexed (else `.gt` an empty Latest would scan everything).
	if mode == modeLive {
		gt := marker
		if latest, ok := existing.Latest(); ok && latest.After(marker) {
			gt = latest
		}
		q.Set("start_time_ms.gt", strconv.FormatInt(gt.UnixMilli(), 10))
		return c.fetchAll(ctx, q, params.Folder)
	}

	// BACKFILL: one ascending window; then advance the cursor (more history) or flip to
	// live (caught up). Window end past `now` means we've reached the present.
	windowEnd := marker.Add(backfillWindow)
	q.Set("start_time_ms.gte", strconv.FormatInt(marker.UnixMilli(), 10))
	q.Set("start_time_ms.lt", strconv.FormatInt(windowEnd.UnixMilli(), 10))
	items, err := c.fetchAll(ctx, q, params.Folder)
	if err != nil {
		return nil, err
	}
	if windowEnd.Before(now) {
		cursor.Set(backfillCursor(windowEnd)) // more history to walk
	} else {
		cursor.Set(liveCursor(now)) // reached the present → steady-state next
	}
	return items, nil
}

// fetchAll pages through every result of one query (newest-first within the query),
// fetching a fresh Bearer per page so a long walk survives token expiry.
func (c Connector) fetchAll(ctx context.Context, q url.Values, folder string) ([]api.RawContent, error) {
	var out []api.RawContent
	// Drop tally, logged at the end so an empty result is legible: did the API return
	// nothing, or did the folder/active/empty filters drop everything it returned?
	var received int
	drops := map[string]int{}
	for {
		token, err := c.tokens.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("readai: token: %w", err)
		}
		page, err := c.fetchPage(ctx, token, q)
		if err != nil {
			return nil, err
		}
		received += len(page.Data)
		for _, m := range page.Data {
			if rc, reason := m.toRawContent(folder); reason == "" {
				out = append(out, rc)
			} else {
				drops[reason]++
			}
		}
		// Stop at the last page; the empty-data guard prevents a spin if the API ever
		// reports has_more with nothing to advance the page cursor past.
		if !page.HasMore || len(page.Data) == 0 {
			slog.Debug("readai: fetched query",
				"folder", folder, "received", received, "kept", len(out),
				"dropped_active", drops["active"], "dropped_folder", drops["folder"],
				"dropped_empty", drops["empty"])
			return out, nil
		}
		q.Set("cursor", page.Data[len(page.Data)-1].ID) // page cursor: after this meeting
	}
}

// clock is the connector's notion of "now" — time.Now by default, overridable in
// tests so window boundaries are deterministic.
func (c Connector) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

type cursorMode int

const (
	modeFresh cursorMode = iota
	modeBackfill
	modeLive
)

// parseCursor decodes the opaque cursor into a mode + its timestamp (0019). An empty
// or unrecognized value is FRESH — safe, since re-deriving just re-backfills (idempotent).
func parseCursor(s string) (cursorMode, time.Time) {
	if rest, ok := strings.CutPrefix(s, cursorBackfillPrefix); ok {
		if ms, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return modeBackfill, time.UnixMilli(ms).UTC()
		}
	}
	if rest, ok := strings.CutPrefix(s, cursorLivePrefix); ok {
		if ms, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return modeLive, time.UnixMilli(ms).UTC()
		}
	}
	return modeFresh, time.Time{}
}

func backfillCursor(t time.Time) string {
	return cursorBackfillPrefix + strconv.FormatInt(t.UnixMilli(), 10)
}
func liveCursor(t time.Time) string {
	return cursorLivePrefix + strconv.FormatInt(t.UnixMilli(), 10)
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

// toRawContent maps a meeting to its RawContent, returning an empty reason to KEEP it or
// a short reason string to DROP it. It drops, in order: still-active meetings ("active" —
// partial transcript, and indexing one would advance the date watermark past a meeting
// whose finished transcript would then never be re-pulled); meetings outside the
// configured folder ("folder"); and meetings with no transcript text ("empty"). The
// reason feeds fetchAll's drop tally so an empty pull is diagnosable.
func (m meeting) toRawContent(folder string) (api.RawContent, string) {
	if m.EndTimeMS == nil {
		return api.RawContent{}, "active"
	}
	if folder != "" && !slices.Contains(m.Folders, folder) {
		return api.RawContent{}, "folder"
	}
	if m.Transcript == nil || m.Transcript.Text == "" {
		return api.RawContent{}, "empty"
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
	}, ""
}
