package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func TestRunCommands(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, exitUsage},
		{"version", []string{"version"}, exitOK},
		{"help", []string{"help"}, exitOK},
		{"unknown", []string{"nope"}, exitUsage},
		{"drill without config", []string{"drill"}, exitUsage},
		{"drill extra argument", []string{"drill", "--config", "x.yml", "extra"}, exitUsage},
		{"drill bad trigger", []string{"drill", "--config", "x.yml", "--trigger", "Not OK"}, exitUsage},
		{"drill missing config file", []string{"drill", "--config", "does-not-exist.yml"}, exitUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if got := run(context.Background(), tt.args, &out, &errOut); got != tt.want {
				t.Fatalf("exit %d, want %d (stderr: %s)", got, tt.want, errOut.String())
			}
		})
	}
}

func TestVersionOutput(t *testing.T) {
	var out bytes.Buffer
	run(context.Background(), []string{"version"}, &out, &bytes.Buffer{})
	if !strings.HasPrefix(out.String(), "recoverproof ") {
		t.Fatalf("unexpected version output: %q", out.String())
	}
}

// setup writes a small database and a config next to it.
func setup(t *testing.T, checks string) (dir, cfgPath string) {
	t.Helper()
	dir = t.TempDir()
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "app.db")}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"CREATE TABLE leads (id INTEGER PRIMARY KEY)",
		"INSERT INTO leads VALUES (1), (2)",
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	cfgPath = filepath.Join(dir, "drill.yml")
	cfg := "drill: cli-test\nsource:\n  type: sqlite\n  path: app.db\nchecks:\n" + checks
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, cfgPath
}

func TestDrillPassWritesReport(t *testing.T) {
	dir, cfg := setup(t, "  min_rows:\n    leads: 2\n")
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg, "--trigger", "ci"}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "PASS cli-test, 7/7 checks passed") {
		t.Errorf("unexpected summary: %q", out.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "recoverproof-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Status  string `json:"status"`
		Trigger string `json:"trigger"`
	}
	if err := json.Unmarshal(data, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Status != "PASS" || rep.Trigger != "ci" {
		t.Errorf("report status %q trigger %q", rep.Status, rep.Trigger)
	}
}

func TestDrillFailExitsOne(t *testing.T) {
	dir, cfg := setup(t, "  min_rows:\n    leads: 50\n")
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &out, &errOut); code != exitDrillFail {
		t.Fatalf("exit %d, want %d", code, exitDrillFail)
	}
	if !strings.Contains(errOut.String(), "data.min_rows.leads: 2 row(s), want at least 50") {
		t.Errorf("failure not listed: %q", errOut.String())
	}
	// The report is written for failed drills too.
	if _, err := os.Stat(filepath.Join(dir, "recoverproof-report.json")); err != nil {
		t.Errorf("report missing after a failed drill: %v", err)
	}
}

func TestReportWriteFailureFailsRun(t *testing.T) {
	// "report" starts at column 0, so it is a top-level key after checks.
	_, cfg := setup(t, "  min_rows:\n    leads: 1\nreport:\n  path: missing-dir/report.json\n")
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &out, &errOut); code != exitDrillFail {
		t.Fatalf("exit %d, want %d (a passing drill whose report cannot be written must fail)", code, exitDrillFail)
	}
	if !strings.Contains(errOut.String(), "report could not be written") {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
}

func TestInvalidConfigExitsTwo(t *testing.T) {
	_, cfg := setup(t, "  integrity: false\n")
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &bytes.Buffer{}, &errOut); code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(errOut.String(), "no checks enabled") {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
}
