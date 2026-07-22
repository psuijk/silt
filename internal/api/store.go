package api

import "context"

// Store is silt's one persistence interface (0013): the vault registry, source
// config, artifact index, cursors, ingestion watermark, run history, and job
// queue. File CONTENT is not here — that is the Blobs provider. SQLite now,
// Postgres later, behind this seam (§4.5, §6.1).
type Store interface {
	// registry + source config — durable (0013)
	ListProjects() ([]Project, error)                   // silt list / update-all
	RegisterProject(p Project) error                    // silt init
	Project(id string) (Project, error)                 // one registry entry (id + vault path)
	LoadConfig(project string) (ProjectConfig, error)   // the live config
	SaveConfig(project string, cfg ProjectConfig) error // UI config-write (add/remove source)

	// per-source detection views (§4.1) — scoped by source_key
	ExistingFor(project, sourceKey string) (Existing, error)
	CursorFor(project, sourceKey string) (Cursor, error) // opaque; only token connectors use it
	SaveCursor(project, sourceKey, token string) error

	// artifact index — files live on disk via Blobs; rows point at them
	PutRawArtifact(a RawArtifact) error // UPSERT keyed by (project, source_key, source_id); latest-only, bumps Seq (0015)
	PutSourceCache(c SourceCache) error // OPTIONAL pre-transform cache (0007)
	ArtifactsForWindow(project string, w Window) ([]ArtifactRef, error)

	// run history + ingestion watermark (0011)
	RecordRun(r RunReport) error
	LastIngested(project string) (Seq, error)       // consumption watermark
	AdvanceIngested(project string, upTo Seq) error // advanced on ingestion ACK

	// job queue — async triggers (§9)
	Enqueue(j Job) error                        // dedupe on EventID
	ClaimJob(ctx context.Context) (*Job, error) // atomic claim for a worker
	CompleteJob(id string, status JobStatus, report *RunReport) error
}
