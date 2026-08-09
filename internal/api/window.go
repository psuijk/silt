package api

// Window selects which artifacts a ManifestWriter renders (§4.4, §7).
type Window string

const (
	// WindowSinceLastIngestion is the default: the delta — artifacts whose Seq is
	// past the ingestion watermark (which advances on ack, not on run — 0011).
	WindowSinceLastIngestion Window = "since_last_ingestion"
	// WindowLatest is the current snapshot: every current artifact. (raw/ is
	// latest-only, 0015 — there are no superseded revisions, so "everything" and
	// "latest" are one and the same; there is no separate "all history" window.)
	WindowLatest Window = "latest"
)
