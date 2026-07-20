package api

import "context"

// Transformer reshapes fetched content into the ingestion-input bytes written to
// raw/. It runs on the way IN (before the raw/ write), only when a source declares
// one. It is DETERMINISTIC and NON-INTERPRETIVE — format/OCR conversion or
// redaction, never summarizing or interpreting; interpretation is ingestion's sole
// job (§4.2, 0007). Same input + transformer version → same output.
//
// A built-in satisfies this directly; an external program satisfies it via the
// exec wire protocol (§5). A failure fails only this item — raw for it is simply
// absent (§4.2).
type Transformer interface {
	// Name is the registry key ("docx_to_md", "redact", ...).
	Name() string
	// Apply takes the fetched (pre-transform) content and returns the content to be
	// written to raw/.
	Apply(ctx context.Context, fetched RawContent) (RawContent, error)
}
