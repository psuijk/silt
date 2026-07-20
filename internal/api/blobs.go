package api

// Blobs is the one door for file CONTENT — the raw/ files and the engine-side
// source cache (§6.3). Local disk now, object storage when embedded (0013),
// behind this seam. Nothing else in the codebase touches the filesystem for
// blob content. The PathResolver decides the path; Blobs just reads/writes it.
type Blobs interface {
	Write(path string, data []byte) error
	Read(path string) ([]byte, error)
}
