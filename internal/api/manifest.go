package api

// ManifestWriter assembles the payload from ArtifactRefs — pointers + light
// provenance only, never file bodies (§4.4, 0002). It also emits a short
// self-describing preamble ("how to read this payload") so the read-contract
// travels with the payload and versions with the format — no out-of-band spec
// (0008). refs come straight from the index (Store.ArtifactsForWindow), so the
// writer never touches content.
type ManifestWriter interface {
	// Name is the registry key ("markdown_manifest", ...).
	Name() string
	// Render returns the full payload text (preamble + pointer list) for refs,
	// formatted per cfg.
	Render(refs []ArtifactRef, cfg OutputConfig) (string, error)
}
