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
