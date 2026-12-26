package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	db, err := sql.Open("sqlite3", filepath.Join(dir, "app.db"))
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

// A report path that names the backup must not cost anyone their backup.
func TestReportNeverReplacesTheBackup(t *testing.T) {
	dir, cfg := setup(t, "  min_rows:\n    leads: 1\nreport:\n  path: app.db\n")
	before, err := os.ReadFile(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &out, &errOut); code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
	after, err := os.ReadFile(filepath.Join(dir, "app.db"))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("the backup changed (%v)", err)
	}
	if !strings.Contains(errOut.String(), "would overwrite the backup") {
		t.Errorf("unexpected stderr: %q", errOut.String())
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

func TestNotifications(t *testing.T) {
	var slackHits, hookHits int
	var hookBody map[string]any
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slackHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer slack.Close()
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookHits++
		_ = json.NewDecoder(r.Body).Decode(&hookBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer denied.Close()

	notifyBlock := "notify:\n  on: %s\n  slack_webhook_env: TEST_SLACK_URL\n  webhook_url_env: TEST_HOOK_URL\n"
	type result struct {
		Status        string
		Notifications []struct{ Target, Status, Detail string }
	}
	run := func(t *testing.T, checks, on, slackURL, hookURL string) (int, result, string) {
		t.Helper()
		t.Setenv("TEST_SLACK_URL", slackURL)
		t.Setenv("TEST_HOOK_URL", hookURL)
		dir, cfg := setup(t, checks+strings.Replace(notifyBlock, "%s", on, 1))
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{"drill", "--config", cfg}, &out, &errOut)
		var res result
		data, err := os.ReadFile(filepath.Join(dir, "recoverproof-report.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatal(err)
		}
		return code, res, errOut.String()
	}
	pass, fail := "  min_rows:\n    leads: 1\n", "  min_rows:\n    leads: 50\n"

	t.Run("failure is sent to both", func(t *testing.T) {
		slackHits, hookHits = 0, 0
		code, res, _ := run(t, fail, "failure", slack.URL, hook.URL)
		if code != exitDrillFail || slackHits != 1 || hookHits != 1 {
			t.Fatalf("exit %d, slack %d, webhook %d", code, slackHits, hookHits)
		}
		if hookBody["status"] != "FAIL" {
			t.Errorf("webhook should get the failed report: %v", hookBody["status"])
		}
		for _, n := range res.Notifications {
			if n.Status != "sent" {
				t.Errorf("%s: %s %q", n.Target, n.Status, n.Detail)
			}
		}
	})
	t.Run("pass is skipped when on is failure", func(t *testing.T) {
		slackHits, hookHits = 0, 0
		code, res, _ := run(t, pass, "failure", slack.URL, hook.URL)
		if code != exitOK || slackHits+hookHits != 0 {
			t.Fatalf("exit %d, sent %d", code, slackHits+hookHits)
		}
		if len(res.Notifications) != 2 || res.Notifications[0].Status != "skipped" {
			t.Errorf("skips must be recorded: %+v", res.Notifications)
		}
	})
	t.Run("pass is sent when on is always", func(t *testing.T) {
		slackHits, hookHits = 0, 0
		if code, _, _ := run(t, pass, "always", slack.URL, hook.URL); code != exitOK || slackHits != 1 || hookHits != 1 {
			t.Fatalf("exit %d, slack %d, webhook %d", code, slackHits, hookHits)
		}
	})
	t.Run("failed notification fails a passing drill", func(t *testing.T) {
		code, res, stderr := run(t, pass, "always", denied.URL+"/secret-path-abc", hook.URL)
		if code != exitDrillFail {
			t.Fatalf("exit %d, want %d", code, exitDrillFail)
		}
		if res.Status != "PASS" {
			t.Errorf("the drill's own status must stay PASS, got %s", res.Status)
		}
		if !strings.Contains(stderr, "slack notification failed: server answered 403") {
			t.Errorf("unexpected stderr: %q", stderr)
		}
		if strings.Contains(stderr, "secret-path-abc") {
			t.Error("webhook URL leaked to stderr")
		}
	})
	t.Run("unset variable is a failure", func(t *testing.T) {
		code, res, _ := run(t, pass, "always", "", hook.URL)
		if code != exitDrillFail || res.Notifications[0].Detail != "TEST_SLACK_URL is not set" {
			t.Fatalf("exit %d, notifications %+v", code, res.Notifications)
		}
	})
	t.Run("a broken alert is noticed when there is nothing to send", func(t *testing.T) {
		for _, tt := range []struct{ url, detail string }{
			{"", "TEST_SLACK_URL is not set"},
			{"http://hooks.example.com/secret-path-abc", "must use https (plain http is only allowed for localhost)"},
			{"secret-path-abc", "not a valid URL"},
		} {
			slackHits, hookHits = 0, 0
			code, res, stderr := run(t, pass, "failure", tt.url, hook.URL)
			if code != exitDrillFail || res.Status != "PASS" || slackHits+hookHits != 0 {
				t.Errorf("%q: exit %d, drill %s, sent %d", tt.url, code, res.Status, slackHits+hookHits)
			}
			if n := res.Notifications; len(n) != 2 || n[0].Status != "failed" || n[0].Detail != tt.detail || n[1].Status != "skipped" {
				t.Errorf("%q: notifications %+v", tt.url, n)
			}
			if !strings.Contains(stderr, "slack notification failed: "+tt.detail) || strings.Contains(stderr, "secret-path-abc") {
				t.Errorf("%q: stderr %q", tt.url, stderr)
			}
		}
	})
	t.Run("plain http to another host is refused", func(t *testing.T) {
		code, res, _ := run(t, pass, "always", "http://hooks.example.com/x", hook.URL)
		if code != exitDrillFail || !strings.Contains(res.Notifications[0].Detail, "https") {
			t.Fatalf("exit %d, notifications %+v", code, res.Notifications)
		}
	})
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
