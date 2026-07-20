package api

// Window selects which artifacts a ManifestWriter renders (§4.4, §7).
type Window string

const (
	// WindowSinceLastIngestion is the default: the delta — artifacts whose Seq is
	// past the ingestion watermark (which advances on ack, not on run — 0011).
	WindowSinceLastIngestion Window = "since_last_ingestion"
	// WindowLatest is the current snapshot: the newest revision of each source,
	// with superseded revisions omitted.
	WindowLatest Window = "latest"
	// WindowAll is every revision of every source, including superseded ones
	// (full history).
	WindowAll Window = "all"
)
