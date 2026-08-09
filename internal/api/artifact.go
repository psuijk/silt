// Package api holds silt's internal seam interfaces and domain types — the
// contract between core and the adapters (connectors, transformers, store,
// manifest writers, server). It is internal on purpose: silt is an app, not an
// importable library (docs/architecture.md §4, ADR 0014).
package api

import "time"

// Seq is a monotonic sequence bumped on every write to a RawArtifact — a new item
// or a content update (0015). The ingestion watermark is a Seq: "pending" =
// artifacts whose Seq is greater than the last-ingested Seq (0011).
type Seq int64

// RawContent is what a Connector.Pull yields for one source item: the native
// bytes as fetched, plus enough metadata to index and lay it out. It is also the
// in/out of Transformer.Apply (fetched content in, ingestion-input out). It is
// not yet persisted — the engine writes it under raw/ and records a RawArtifact.
type RawContent struct {
	SourceID   string            // stable id of this item within its source
	MIME       string            // native mime of Bytes
	Ext        string            // filename extension without the dot (e.g. "md", "vtt"); the producer declares it, feeds {ext} (§6.2). A transform sets its OUTPUT ext.
	Bytes      []byte            // the content itself
	Title      string            // optional human label (flows to ArtifactRef.Title)
	OccurredAt *time.Time        // semantic timestamp (e.g. meeting date), if the source has one
	Metadata   map[string]string // connector-specific extras, exposed to layout as {meta.<key>}
}

// RawArtifact is the indexed CURRENT ingestion-input file for one source item —
// the row pointing at a file under a vault's raw/. When a source transforms, that
// file is the transform output; otherwise the fetched bytes. Latest-only: a changed
// item overwrites its file and updates this row — one row per
// (ProjectID, SourceKey, SourceID), no revisions or history (0015).
type RawArtifact struct {
	Seq         Seq        // monotonic write sequence; bumped on each update (0011/0015)
	ProjectID   string     // owning project id (Project.ID)
	SourceKey   string     // which source owns this artifact
	SourceType  string     // the source's connector type
	SourceID    string     // the source's NATIVE item id (gdoc doc_id, Jira key, meeting id); unique within its SourceKey
	FetchedAt   time.Time  // when silt last pulled it
	OccurredAt  *time.Time // semantic timestamp, if any
	NativeMIME  string     // mime of the source (pre-transform) bytes
	ContentHash string     // hash of the SOURCE (pre-transform) bytes — the detection key (0007)
	PayloadPath string     // path to the raw/ file on disk
	Title       string     // optional human label
	Metadata    map[string]string
}

// SourceCache is the optional retained pre-transform bytes for a transformed
// artifact, kept engine-side so the transform can be re-run without re-fetching
// (and for audit). Not used for detection — that is RawArtifact.ContentHash
// (0007). There is no downstream derived/ layer.
type SourceCache struct {
	RawArtifactSeq Seq    // the RawArtifact this cache produced
	Transformer    string // which transformer was applied
	Path           string // engine-side path to the cached pre-transform bytes
	CreatedAt      time.Time
}

// ArtifactRef is a pointer + light provenance drawn from the index — never a
// file body. The payload manifest is assembled entirely from these, which is what
// lets it stay a manifest of pointers (§4.4, ADR 0002).
type ArtifactRef struct {
	SourceKey  string
	SourceType string
	Path       string     // the raw/ file the manifest points at
	Title      string     // optional
	OccurredAt *time.Time // optional
	FetchedAt  time.Time
	Seq        Seq // monotonic write sequence (0011); the max Seq across a delta is its ack mark (0021)
}

// PendingStatus summarizes a project's un-ingested delta for the agent surface
// (0011/0021): how many artifacts are newer than the ingestion watermark, the Mark to
// ack them with (the max Seq in the delta; 0 = nothing pending), and the newest source
// date among them (so an agent can weigh "payload as of X" against today). It is the
// cheap check an agent makes on interaction before deciding whether to ingest.
type PendingStatus struct {
	Pending        int        // count of artifacts newer than the watermark
	Mark           Seq        // max Seq in the delta — the token passed back to Ack (0 if none pending)
	LatestOccurred *time.Time // newest OccurredAt (else FetchedAt) among pending; nil if none
}
