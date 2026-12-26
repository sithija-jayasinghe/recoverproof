// Package report defines the evidence report a drill produces.
//
// The report is fail-closed: a drill passes only when at least one check ran
// and every check passed. A check that was skipped or could not run counts as
// a failure. Every field is always present in the JSON (a value that does not
// apply is null), so reports can be compared and copied into spreadsheets
// without missing columns.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	// Name identifies the check, for example "data.integrity".
	Name string `json:"name"`
	// Stage groups checks: "precheck", "restore", "data", "files",
	// "app", "cleanup" or, when a bug stopped it, "drill".
	Stage  string `json:"stage"`
	Status Status `json:"status"`
	// Detail says what was found, or why the check failed. It never holds
	// row data.
	Detail     string  `json:"detail"`
	DurationMS float64 `json:"duration_ms"`
}

// Source describes the backup that was tested.
type Source struct {
	Type       string `json:"type"`
	Path       string `json:"path"`
	SizeBytes  int64  `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	ModifiedAt string `json:"modified_at"`
	// ETag is the object's ETag for S3 sources, empty for local files. It
	// is an identifier, not a checksum.
	ETag string `json:"etag"`
	// RestoreTool is the program that restored the backup, such as
	// "litestream 0.5.21 (/usr/local/bin/litestream)", empty when
	// Recoverproof restored it itself.
	RestoreTool string `json:"restore_tool"`
}

// Recovery holds the recovery point (RPO) and recovery time (RTO) evidence.
// A null target means none was set.
type Recovery struct {
	RestoreSeconds   float64  `json:"restore_duration_seconds"`
	RTOTargetSeconds *float64 `json:"rto_target_seconds"`
	RTOMet           *bool    `json:"rto_met"`
	NewestDataAt     string   `json:"newest_data_at"`
	DataAgeSeconds   *float64 `json:"data_age_seconds"`
	RPOTargetSeconds *float64 `json:"rpo_target_seconds"`
	RPOMet           *bool    `json:"rpo_met"`
}

// Notification is the outcome of sending the result somewhere.
type Notification struct {
	// Target is "slack" or "webhook".
	Target string `json:"target"`
	// Status is "sent", "failed" or "skipped".
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Notification statuses.
const (
	NotifySent    = "sent"
	NotifyFailed  = "failed"
	NotifySkipped = "skipped"
)

// App is what ran in an app drill.
type App struct {
	// Docker is the engine's version and address.
	Docker string `json:"docker"`
	// ReadySeconds is how long the app took to start, or null if it did not.
	ReadySeconds *float64 `json:"ready_seconds"`
	// Images maps each service to the ID of the image that ran.
	Images map[string]string `json:"images"`
}

// Files describes a files backup. It has counts and never a file's name,
// which can be personal data. What is not known is null or empty.
type Files struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// SizeBytes, SHA256 and ModifiedAt are of the archive. A folder has none.
	SizeBytes  *int64 `json:"size_bytes"`
	SHA256     string `json:"sha256"`
	ModifiedAt string `json:"modified_at"`
	ETag       string `json:"etag"`
	// FileCount and FileBytes are what the backup holds.
	FileCount *int   `json:"file_count"`
	FileBytes *int64 `json:"file_bytes"`
	// RestoredTo is where the app got them, as SERVICE:/path, or empty.
	RestoredTo string `json:"restored_to"`
	// LeftOutDatabase and LeftOutHidden count what the app did not get: old
	// copies of its database, and files where it has another mount.
	LeftOutDatabase *int `json:"left_out_database"`
	LeftOutHidden   *int `json:"left_out_hidden"`
}

// Report is the evidence record for one drill run.
type Report struct {
	Tool       string   `json:"tool"`
	Version    string   `json:"version"`
	Drill      string   `json:"drill"`
	Trigger    string   `json:"trigger"`
	StartedAt  string   `json:"started_at"`
	FinishedAt string   `json:"finished_at"`
	DurationS  float64  `json:"duration_seconds"`
	Status     Status   `json:"status"`
	Source     Source   `json:"source"`
	Recovery   Recovery `json:"recovery"`
	// App is about the app that was started, or null when the config has no
	// app.
	App *App `json:"app"`
	// Files are the files backups that were tested with the database, empty
	// when the config has none.
	Files  []Files `json:"files"`
	Checks []Check `json:"checks"`
	// Errors lists every failed check as "name: detail", so a failure can be
	// read without scanning all checks.
	Errors []string `json:"errors"`
	// Notifications records each notification and whether it was sent. It
	// is filled in after sending, so a webhook receives it empty.
	Notifications []Notification `json:"notifications"`

	started time.Time
}

// New starts a report for the named drill.
func New(drill, trigger, version string, now time.Time) *Report {
	now = now.UTC()
	return &Report{
		Tool:          "recoverproof",
		Version:       version,
		Drill:         drill,
		Trigger:       trigger,
		StartedAt:     now.Format(TimeFormat),
		Status:        Fail,
		Files:         []Files{},
		Checks:        []Check{},
		Errors:        []string{},
		Notifications: []Notification{},
		started:       now,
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

// WriteFile writes the report to path atomically: it writes a temporary file
// in the same directory and renames it, so a reader never sees half a report.
func (r *Report) WriteFile(path string) (err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".recoverproof-report-*.json")
	if err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = r.WriteJSON(tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write report: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	// Reports hold no secrets or row data, so they may be readable by others.
	if err = os.Chmod(tmp.Name(), 0o644); err != nil { // #nosec G302 -- report is not secret
		return fmt.Errorf("write report: %w", err)
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}
