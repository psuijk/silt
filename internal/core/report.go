package core

import (
	"time"

	"github.com/psuijk/silt/internal/api"
)

// runReport accumulates one Run's outcome into an api.RunReport. It exists so the
// run loop reads like §8.1: one *api.SourceReport per source, mutated as that
// source's items succeed or fail. Failure isolation is visible here — a failed
// Pull or item is a count + error on the source, never a failed run (§8.1).
type runReport struct {
	rep api.RunReport
}

// newRunReport opens a report for a project (PROJECT lifecycle begin, §8.1).
func newRunReport(project string) *runReport {
	return &runReport{rep: api.RunReport{ProjectID: project, StartedAt: time.Now()}}
}

// add records one source's finished report. The loop builds the SourceReport as a
// local value and hands it over here, so no pointer into the slice can dangle.
func (r *runReport) add(sr api.SourceReport) {
	r.rep.Sources = append(r.rep.Sources, sr)
}

// finish stamps the end time and returns the assembled report.
func (r *runReport) finish() api.RunReport {
	r.rep.FinishedAt = time.Now()
	return r.rep
}
