package report

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func TestNoChecksFails(t *testing.T) {
	r := New("demo", "manual", "dev", t0)
	r.Finish(t0.Add(time.Second))
	if r.Passed() {
		t.Fatal("a drill with no checks must fail")
	}
	if len(r.Errors) != 1 {
		t.Fatalf("want 1 error, got %v", r.Errors)
	}
}

func TestAllPass(t *testing.T) {
	r := New("demo", "manual", "dev", t0)
	r.Add(Check{Name: "db.integrity", Stage: "data", Status: Pass})
	r.Add(Check{Name: "app.health", Stage: "app", Status: Pass})
	r.Finish(t0.Add(90 * time.Second))
	if !r.Passed() {
		t.Fatalf("want PASS, got %s (%v)", r.Status, r.Errors)
	}
	if r.DurationS != 90 {
		t.Fatalf("want 90s, got %v", r.DurationS)
	}
}

func TestOneFailureFailsDrill(t *testing.T) {
	r := New("demo", "manual", "dev", t0)
	r.Add(Check{Name: "db.integrity", Status: Pass})
	r.Add(Check{Name: "app.health", Status: Fail, Detail: "GET /health returned 502"})
	r.Finish(t0)
	if r.Passed() {
		t.Fatal("one failed check must fail the drill")
	}
	if len(r.Errors) != 1 || r.Errors[0] != "app.health: GET /health returned 502" {
		t.Fatalf("unexpected errors: %v", r.Errors)
	}
}

func TestUnknownStatusCountsAsFailure(t *testing.T) {
	r := New("demo", "manual", "dev", t0)
	r.Add(Check{Name: "files.present", Status: "SKIPPED"})
	r.Finish(t0)
	if r.Passed() || r.Checks[0].Status != Fail {
		t.Fatal("a skipped check must be recorded as a failure")
	}
}

func TestJSONHasEveryField(t *testing.T) {
	r := New("demo", "manual", "dev", t0)
	r.Finish(t0)
	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"tool", "version", "drill", "trigger", "started_at", "finished_at", "duration_seconds", "status", "source", "recovery", "app", "files", "checks", "errors", "notifications"} {
		if _, ok := m[k]; !ok {
			t.Errorf("field %q missing from JSON", k)
		}
	}
	rec, _ := m["recovery"].(map[string]any)
	for _, k := range []string{"restore_duration_seconds", "rto_target_seconds", "rto_met", "newest_data_at", "data_age_seconds", "rpo_target_seconds", "rpo_met"} {
		if _, ok := rec[k]; !ok {
			t.Errorf("recovery field %q missing from JSON (should be null when unset)", k)
		}
	}
	if m["started_at"] != "2026-12-21 10:00:00 UTC" {
		t.Errorf("unexpected time format: %v", m["started_at"])
	}
}
