// Package drill runs a recovery drill and records the evidence.
//
// A SQLite drill:
//  1. prechecks the backup file (exists, SQLite header, no -wal or -journal
//     beside it),
//  2. copies it into a private sandbox directory, hashing it on the way, and
//     opens the copy (the original is never opened by SQLite),
//  3. runs the configured checks on the copy,
//  4. starts the app on a copy of its own, if the config has one,
//  5. removes the sandbox.
//
// Files that belong to the database are restored with it, compared with what
// it lists, and given to the app.
//
// Every configured check appears in the report. When an earlier step fails,
// the checks that could not run are recorded as failures, never skipped.
package drill

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"runtime/debug"
	"sort"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// clockSkew is how far in the future the newest data may be before the
// freshness check treats it as a clock or data problem.
const clockSkew = 5 * time.Minute

// Options holds run-time settings that are not part of the config file.
type Options struct {
	Version string
	Trigger string
	// Now returns the current time. Tests replace it.
	Now func() time.Time
	// TempDir is where the sandbox directory is made. Empty means the
	// system default.
	TempDir string
	// Getenv reads environment variables (S3 credentials). Tests replace
	// it. Nil means os.Getenv.
	Getenv func(string) string
	// Program is the Recoverproof program that app drills run inside the
	// drill's network. Empty means this one.
	Program string
	// Crashed gets the stack when a bug stops the drill. It has no values
	// from the backup.
	Crashed func(stack []byte)
}

// Run runs the drill described by cfg and returns its finished report.
func Run(ctx context.Context, cfg *config.Config, opt Options) *report.Report {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Getenv == nil {
		opt.Getenv = os.Getenv
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Timeout))
	defer cancel()

	r := report.New(cfg.Drill, opt.Trigger, opt.Version, opt.Now())
	r.Source.Type = cfg.Source.Type
	r.Source.Path = cfg.Source.Path
	if cfg.Source.S3 != nil {
		r.Source.Path = cfg.Source.S3.Location()
	}
	if cfg.Source.Litestream != nil {
		r.Source.Path = cfg.Source.Litestream.URL
	}
	for _, f := range cfg.Files {
		r.Files = append(r.Files, report.Files{Name: f.Name, Path: f.Location()})
	}
	setTargets(r, cfg)

	d := &run{cfg: cfg, opt: opt, r: r}
	d.executeSafely(ctx)
	r.Finish(opt.Now())
	return r
}

// executeSafely is execute for a drill that may hit a bug and panic. That must
// still end in a failed report and an alert. By then, execute has removed the
// sandbox and the app.
func (d *run) executeSafely(ctx context.Context) {
	defer func() {
		if p := recover(); p == nil {
			return
		}
		if d.opt.Crashed != nil {
			d.opt.Crashed(debug.Stack())
		}
		// Without the reason, which could have data in it.
		d.fail("drill.crashed", "drill", "a bug in Recoverproof stopped the drill; run it by hand to see where, and please report it")
		// The checks that it did not get to.
		done, seen := d.r.Checks, map[string]bool{}
		for _, c := range done {
			seen[c.Name] = true
		}
		d.r.Checks = nil
		d.notRun("the drill crashed")
		for _, c := range d.r.Checks {
			if !seen[c.Name] {
				done = append(done, c)
			}
		}
		d.r.Checks = done
	}()
	d.execute(ctx)
}

type run struct {
	cfg *config.Config
	opt Options
	r   *report.Report
}

// fetchFunc brings the backup into the sandbox directory. It records its
// own steps and reports whether they all passed.
type fetchFunc func(dir string) (copyResult, bool)

func (d *run) execute(ctx context.Context) {
	sweepSandboxes(d.opt.TempDir, time.Now())

	// 1. Prechecks, which depend on where the backup is.
	var fetch fetchFunc
	switch {
	case d.cfg.Source.S3 != nil:
		fetch = d.prepareS3(ctx)
	case d.cfg.Source.Litestream != nil:
		fetch = d.prepareLitestream(ctx)
	default:
		fetch = d.prepareLocal(ctx)
	}
	var app *appRun
	if fetch != nil && d.cfg.App != nil {
		// Checked now, because a long restore would only delay the news.
		app = d.prepareApp(ctx)
		defer app.close()
	}
	var fr *filesRun
	filesOK := true
	if fetch != nil {
		fr, filesOK = d.prepareFiles(ctx, app)
	}
	if fetch == nil || app != nil && !app.usable || !filesOK {
		d.notRun("a precheck failed")
		return
	}

	// 2. Restore into a sandbox.
	dir, err := newSandbox(d.opt.TempDir, time.Now().Add(time.Duration(d.cfg.Timeout)))
	if err != nil {
		d.fail("restore.sandbox", "restore", fmt.Sprintf("cannot create sandbox directory: %v", err))
		d.notRun("the sandbox could not be created")
		return
	}
	defer func() {
		// Restored data must not be left behind unnoticed.
		if err := removeAll(dir); err != nil {
			d.fail("cleanup.sandbox", "cleanup", fmt.Sprintf("cannot remove the sandbox with the restored data: %v", err))
		}
	}()

	restoreStart := d.opt.Now()
	cp, ok := fetch(dir)
	if !ok {
		d.notRun("the backup could not be restored")
		return
	}
	var db *sql.DB
	if !d.step("restore.open", "restore", func() error {
		var err error
		db, err = openSandbox(ctx, cp.path)
		return err
	}) {
		d.notRun("the restored copy could not be opened")
		return
	}
	defer func() { _ = db.Close() }()
	filesOK = fr.restore(ctx, dir)
	restoreTime := d.opt.Now().Sub(restoreStart)
	d.r.Recovery.RestoreSeconds = restoreTime.Seconds()

	// 3. Checks on the restored copy.
	ch := d.cfg.Checks
	if target := time.Duration(ch.RestoreTimeTarget); target > 0 {
		met := restoreTime <= target
		d.r.Recovery.RTOMet = &met
		d.record("restore.time_target", "restore", time.Duration(0), boolErr(met,
			fmt.Sprintf("restore took %s, target %s", restoreTime.Round(time.Millisecond), target)))
	}
	if ch.IntegrityEnabled() {
		d.step("data.integrity", "data", func() error { return checkIntegrity(ctx, db) })
	}
	if ch.ForeignKeys {
		d.step("data.foreign_keys", "data", func() error { return checkForeignKeys(ctx, db) })
	}
	for _, table := range sortedKeys(ch.MinRows) {
		want := int64(ch.MinRows[table])
		d.step("data.min_rows."+table, "data", func() error {
			n, err := countRows(ctx, db, table)
			if err != nil {
				return fmt.Errorf("cannot count rows: %w", err)
			}
			if n < want {
				return fmt.Errorf("%d row(s), want at least %d", n, want)
			}
			return nil
		})
	}
	if f := ch.Freshness; f != nil {
		d.step("data.freshness", "data", func() error { return d.freshness(ctx, db, f) })
	}
	for _, a := range ch.SQL {
		d.step("data.sql."+a.Name, "data", func() error {
			v, err := singleValue(ctx, db, a.Query)
			if err != nil {
				return err
			}
			return compareExpect(v, a.Expect)
		})
	}

	fr.check(ctx, db, app)

	// 4. The app, on its own copy.
	if app == nil {
		return
	}
	if !filesOK {
		d.appNotRun(appSteps(d.cfg.App), "a files backup could not be restored")
		return
	}
	_ = db.Close()
	app.execute(ctx, cp, fr)
}

// prepareLocal prechecks a local backup file and returns how to copy it.
func (d *run) prepareLocal(ctx context.Context) fetchFunc {
	var src backupFile
	ok := d.step("precheck.file", "precheck", func() error {
		var err error
		src, err = statBackup(d.cfg.Source.Path)
		if err == nil {
			d.r.Source.SizeBytes = src.size
			d.r.Source.ModifiedAt = src.modTime.UTC().Format(report.TimeFormat)
		}
		return err
	}) &&
		d.step("precheck.sqlite_header", "precheck", func() error { return checkHeader(src.path) }) &&
		d.step("precheck.sidecar_files", "precheck", func() error { return checkSidecars(d.cfg.Source.Path, src.path) })
	if !ok {
		return nil
	}
	return func(dir string) (copyResult, bool) {
		var cp copyResult
		ok := d.step("restore.copy", "restore", func() error {
			var err error
			cp, err = copyToSandbox(ctx, src, dir)
			if err == nil {
				d.r.Source.SHA256 = cp.sha256
			}
			return err
		})
		return cp, ok
	}
}

func (d *run) freshness(ctx context.Context, db *sql.DB, f *config.Freshness) error {
	v, err := singleTime(ctx, db, f.Query)
	if err != nil {
		return err
	}
	newest, err := parseTimestamp(v)
	if err != nil {
		return err
	}
	now := d.opt.Now().UTC()
	age := now.Sub(newest)
	ageS := age.Seconds()
	d.r.Recovery.NewestDataAt = newest.Format(report.TimeFormat)
	d.r.Recovery.DataAgeSeconds = &ageS
	maxAge := time.Duration(f.MaxAge)
	met := age >= -clockSkew && age <= maxAge
	d.r.Recovery.RPOMet = &met
	if age < -clockSkew {
		return fmt.Errorf("newest data is %s in the future; check the clock or the data", (-age).Round(time.Second))
	}
	if age > maxAge {
		return fmt.Errorf("newest data is %s old, target %s", age.Round(time.Second), maxAge)
	}
	return nil
}

// step runs fn as a named check and reports whether it passed.
func (d *run) step(name, stage string, fn func() error) bool {
	start := d.opt.Now()
	err := fn()
	return d.record(name, stage, d.opt.Now().Sub(start), err)
}

// stepNote is step for checks that describe what they found when they pass.
func (d *run) stepNote(name, stage string, fn func() (string, error)) bool {
	start := d.opt.Now()
	note, err := fn()
	ok := d.record(name, stage, d.opt.Now().Sub(start), err)
	if ok && note != "" {
		d.r.Checks[len(d.r.Checks)-1].Detail = note
	}
	return ok
}

func (d *run) record(name, stage string, took time.Duration, err error) bool {
	c := report.Check{Name: name, Stage: stage, Status: report.Pass, Detail: "ok", DurationMS: float64(took.Microseconds()) / 1000}
	if err != nil {
		c.Status = report.Fail
		c.Detail = err.Error()
	}
	d.r.Add(c)
	return err == nil
}

func (d *run) fail(name, stage, detail string) {
	d.r.Add(report.Check{Name: name, Stage: stage, Status: report.Fail, Detail: detail})
}

// notRun records every configured check that could not run as a failure.
func (d *run) notRun(why string) {
	detail := "not run: " + why
	ch := d.cfg.Checks
	if ch.RestoreTimeTarget > 0 {
		d.fail("restore.time_target", "restore", detail)
	}
	if ch.IntegrityEnabled() {
		d.fail("data.integrity", "data", detail)
	}
	if ch.ForeignKeys {
		d.fail("data.foreign_keys", "data", detail)
	}
	for _, table := range sortedKeys(ch.MinRows) {
		d.fail("data.min_rows."+table, "data", detail)
	}
	if ch.Freshness != nil {
		d.fail("data.freshness", "data", detail)
	}
	for _, a := range ch.SQL {
		d.fail("data.sql."+a.Name, "data", detail)
	}
	for i := range d.cfg.Files {
		d.filesNotRun(&d.cfg.Files[i], why)
	}
	if d.cfg.App != nil {
		d.appNotRun(appSteps(d.cfg.App), why)
	}
}

func setTargets(r *report.Report, cfg *config.Config) {
	if t := time.Duration(cfg.Checks.RestoreTimeTarget); t > 0 {
		s := t.Seconds()
		r.Recovery.RTOTargetSeconds = &s
	}
	if f := cfg.Checks.Freshness; f != nil {
		s := time.Duration(f.MaxAge).Seconds()
		r.Recovery.RPOTargetSeconds = &s
	}
}

func boolErr(ok bool, msg string) error {
	if ok {
		return nil
	}
	return fmt.Errorf("%s", msg)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
