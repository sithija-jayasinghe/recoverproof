package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// alertServer records the reports it receives.
func alertServer(t *testing.T) (got *[]map[string]any) {
	t.Helper()
	got = &[]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		*got = append(*got, m)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TEST_HOOK_URL", srv.URL)
	return got
}

const alertBlock = "notify:\n  webhook_url_env: TEST_HOOK_URL\n"

func wantOneFailure(t *testing.T, got []map[string]any, check string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("got %d alerts, want 1", len(got))
	}
	if got[0]["status"] != "FAIL" || !strings.Contains(mustJSON(t, got[0]["errors"]), check) {
		t.Errorf("alert is %v with errors %v; want FAIL naming %s", got[0]["status"], got[0]["errors"], check)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInterruptedDrillStillAlerts(t *testing.T) {
	got := alertServer(t)
	dir, cfg := setup(t, "  sql:\n    - name: endless\n      query: WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT count(*) FROM n\n      expect: 1\n"+alertBlock)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	var errOut bytes.Buffer
	if code := run(ctx, []string{"drill", "--config", cfg}, &bytes.Buffer{}, &errOut); code != exitDrillFail {
		t.Fatalf("exit %d, want %d", code, exitDrillFail)
	}
	wantOneFailure(t, *got, "data.sql.endless")
	if strings.Contains(errOut.String(), "notification failed") {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "recoverproof-report.json"))
	if err != nil || !strings.Contains(string(data), `"status": "sent"`) {
		t.Errorf("the report must record the sent alert (%v)", err)
	}
}

func TestUnwritableReportAlerts(t *testing.T) {
	got := alertServer(t)
	_, cfg := setup(t, "  min_rows:\n    leads: 1\nreport:\n  path: missing-dir/report.json\n"+alertBlock)
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &bytes.Buffer{}, &errOut); code != exitDrillFail {
		t.Fatalf("exit %d, want %d", code, exitDrillFail)
	}
	wantOneFailure(t, *got, "report.write")
	if !strings.Contains(errOut.String(), "the drill was PASS but its report could not be written") {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
}

func TestInvalidConfigAlerts(t *testing.T) {
	got := alertServer(t)
	_, cfg := setup(t, "  min_rows:\n    leads: s3cr3t-value\n"+alertBlock)
	var errOut bytes.Buffer
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &bytes.Buffer{}, &errOut); code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
	wantOneFailure(t, *got, "config.valid")
	if (*got)[0]["drill"] != "cli-test" {
		t.Errorf("drill %v, want cli-test", (*got)[0]["drill"])
	}
	if strings.Contains(mustJSON(t, *got), "s3cr3t") {
		t.Error("the alert must not quote the config")
	}

	// Without a usable notify block there is nowhere to send to.
	*got = nil
	_, cfg = setup(t, "  integrity: false\nnotify:\n  on: sometimes\n  webhook_url_env: TEST_HOOK_URL\n")
	if code := run(context.Background(), []string{"drill", "--config", cfg}, &bytes.Buffer{}, &errOut); code != exitUsage || len(*got) != 0 {
		t.Fatalf("exit %d with %d alerts, want %d with none", code, len(*got), exitUsage)
	}
}
