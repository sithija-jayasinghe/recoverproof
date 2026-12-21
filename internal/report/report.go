// Package report defines the evidence report a drill produces.
//
// The report is fail-closed: a drill passes only when at least one check ran
// and every check passed. A check that was skipped or could not run counts as
// a failure. Every field is always present in the JSON, so reports can be
// compared and copied into spreadsheets without missing columns.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// Status is the outcome of a check or a whole drill.
type Status string

const (
	Pass Status = "PASS"
	Fail Status = "FAIL"
)

// TimeFormat is used for every timestamp in a report: readable, unambiguous
// and safe to paste into a spreadsheet.
const TimeFormat = "2006-01-02 15:04:05 UTC"

// Check is the result of one verification step.
type Check struct {
	// Name identifies the check, for example "db.integrity" or "app.health".
	Name string `json:"name"`
	// Stage groups checks: "precheck", "restore", "data", "app" or "security".
	Stage  string `json:"stage"`
	Status Status `json:"status"`
	// Detail says what was found, or why the check failed.
	Detail     string  `json:"detail"`
	DurationMS float64 `json:"duration_ms"`
}

// Report is the evidence record for one drill run.
type Report struct {
	Tool       string  `json:"tool"`
	Version    string  `json:"version"`
	Drill      string  `json:"drill"`
	Trigger    string  `json:"trigger"`
	StartedAt  string  `json:"started_at"`
	FinishedAt string  `json:"finished_at"`
	DurationS  float64 `json:"duration_seconds"`
	Status     Status  `json:"status"`
	Checks     []Check `json:"checks"`
	// Errors lists every failed check as "name: detail", so a failure can be
	// read without scanning all checks.
	Errors []string `json:"errors"`

	started time.Time
}

// New starts a report for the named drill.
func New(drill, trigger, version string, now time.Time) *Report {
	now = now.UTC()
	return &Report{
		Tool:      "recoverproof",
		Version:   version,
		Drill:     drill,
		Trigger:   trigger,
		StartedAt: now.Format(TimeFormat),
		Status:    Fail,
		Checks:    []Check{},
		Errors:    []string{},
		started:   now,
	}
}

// Add records a check result. Any status other than Pass is stored as Fail.
func (r *Report) Add(c Check) {
	if c.Status != Pass {
		c.Status = Fail
	}
	r.Checks = append(r.Checks, c)
}

// Finish closes the report and works out the overall status.
func (r *Report) Finish(now time.Time) {
	now = now.UTC()
	r.FinishedAt = now.Format(TimeFormat)
	r.DurationS = now.Sub(r.started).Seconds()
	r.Errors = []string{}

	if len(r.Checks) == 0 {
		r.Status = Fail
		r.Errors = append(r.Errors, "drill: no checks ran")
		return
	}
	r.Status = Pass
	for _, c := range r.Checks {
		if c.Status != Pass {
			r.Status = Fail
			r.Errors = append(r.Errors, fmt.Sprintf("%s: %s", c.Name, c.Detail))
		}
	}
}

// Passed reports whether the drill passed.
func (r *Report) Passed() bool { return r.Status == Pass }

// WriteJSON writes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}
