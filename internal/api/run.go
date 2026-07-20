package api

import "time"

// RunReport is the outcome of one Engine.Run: per-source counts and captured
// errors, plus run-level timing. Failure isolation is visible here — a failed
// source or item shows up as a count + error, never as a failed run (§3, §8.1).
type RunReport struct {
	ProjectID  string
	StartedAt  time.Time
	FinishedAt time.Time
	Sources    []SourceReport
}

// SourceReport is one source's slice of a RunReport.
type SourceReport struct {
	Key         string
	Pulled      int      // items Pull returned
	Written     int      // raw/ artifacts written + indexed
	Transformed int      // items whose transform succeeded
	Failed      int      // items that failed (e.g. transform error); raw for them is absent
	Errors      []string // captured errors, incl. transformer stderr
}

// JobStatus is the lifecycle state of a queued Job (serve/async, §9).
type JobStatus string

const (
	JobPending JobStatus = "pending"
	JobClaimed JobStatus = "claimed"
	JobDone    JobStatus = "done"
	JobFailed  JobStatus = "failed"
)

// Job is a queued unit of work for async triggers (a webhook worker, §9). EventID
// is optional and UNIQUE — it gives webhook retries idempotency.
type Job struct {
	ID         string
	ProjectID  string
	SourceKey  string // optional; empty = whole project
	EventID    string // optional; UNIQUE for webhook idempotency
	Status     JobStatus
	EnqueuedAt time.Time
	ClaimedAt  *time.Time
	Attempts   int
}
