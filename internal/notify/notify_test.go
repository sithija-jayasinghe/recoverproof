package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

func sampleReport(pass bool) *report.Report {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	r := report.New("trace-db", "schedule", "v0.2.0", t0)
	r.Source.Path = "s3://backups/app/backup.db"
	r.Add(report.Check{Name: "data.integrity", Status: report.Pass})
	if !pass {
		r.Add(report.Check{Name: "data.freshness", Status: report.Fail, Detail: "newest data is 3d old, target 2d"})
	}
	r.Finish(t0.Add(time.Minute))
	return r
}

func fastSender() *Sender {
	s := New()
	s.backoff = time.Millisecond
	return s
}

func TestSlackMessage(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if err := fastSender().Send(context.Background(), Target{Kind: "slack", URL: srv.URL}, sampleReport(false)); err != nil {
		t.Fatal(err)
	}
	text := got["text"]
	for _, want := range []string{"trace-db", "FAIL", "1/2 checks passed", "s3://backups/app/backup.db", "`data.freshness`: newest data is 3d old"} {
		if !strings.Contains(text, want) {
			t.Errorf("Slack text missing %q:\n%s", want, text)
		}
	}
}

func TestWebhookGetsFullReport(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := fastSender().Send(context.Background(), Target{Kind: "webhook", URL: srv.URL}, sampleReport(true)); err != nil {
		t.Fatal(err)
	}
	if got["status"] != "PASS" || got["drill"] != "trace-db" || got["checks"] == nil {
		t.Fatalf("webhook did not get the report: %v", got)
	}
}

func TestRetriesServerErrorsOnly(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if err := fastSender().Send(context.Background(), Target{Kind: "slack", URL: srv.URL}, sampleReport(true)); err != nil {
		t.Fatalf("a 502 followed by 200 should succeed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("got %d calls, want 2", calls.Load())
	}

	calls.Store(0)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer bad.Close()
	err := fastSender().Send(context.Background(), Target{Kind: "slack", URL: bad.URL}, sampleReport(true))
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("got %v, want a 403 error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("a 403 must not be retried, got %d calls", calls.Load())
	}
}

func TestErrorsNeverContainTheURLOrBody(t *testing.T) {
	secretPath := "/services/T000/B000/s3cr3tT0k3n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "invalid_token for "+secretPath)
	}))
	defer srv.Close()

	errs := []error{
		fastSender().Send(context.Background(), Target{Kind: "slack", URL: srv.URL + secretPath}, sampleReport(true)),
		// Nothing listens on port 1: a connection error.
		fastSender().Send(context.Background(), Target{Kind: "slack", URL: "http://127.0.0.1:1" + secretPath}, sampleReport(true)),
	}
	for _, err := range errs {
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("secret URL or response body leaked: %v", err)
		}
	}
}

func TestRedirectRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	err := fastSender().Send(context.Background(), Target{Kind: "webhook", URL: srv.URL}, sampleReport(true))
	if err == nil || !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("got %v, want redirect refused", err)
	}
}

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"https://hooks.slack.com/services/x", "http://localhost:8080/h", "http://127.0.0.1/h"} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("%s should be accepted: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "http://example.com/h", "ftp://x/y", "hooks.slack.com/x", "https://"} {
		if err := CheckURL(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestSlackTextEscapesMarkup(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	r := report.New("<!channel> app & co", "schedule", "v0.2.1", t0)
	r.Source.Path = "s3://b/`odd`<https://evil.example|x>.db"
	r.Add(report.Check{Name: "data.sql.<@U123> rows", Status: report.Fail, Detail: "got 3, want <2 & >0"})
	r.Finish(t0.Add(time.Minute))

	text := SlackText(r)
	for _, bad := range []string{"<!channel>", "<@U123>", "<https://", "`odd`", " & "} {
		if strings.Contains(text, bad) {
			t.Errorf("Slack text contains unescaped %q:\n%s", bad, text)
		}
	}
	for _, want := range []string{"&lt;!channel&gt; app &amp; co", "&lt;@U123&gt;", "want &lt;2 &amp; &gt;0", "'odd'"} {
		if !strings.Contains(text, want) {
			t.Errorf("Slack text missing %q:\n%s", want, text)
		}
	}
	// Recoverproof's own markup is kept.
	for _, want := range []string{":rotating_light:", "*FAIL*", "\n• "} {
		if !strings.Contains(text, want) {
			t.Errorf("Slack text lost its own markup %q:\n%s", want, text)
		}
	}
}

func TestSlackTextKeepsCheckNamesFromBecomingLinks(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	r := report.New("app", "schedule", "v0.2.1", t0)
	r.Add(report.Check{Name: "data.sql.no NULL `emails`", Status: report.Fail, Detail: "got 1, want 0"})
	r.Add(report.Check{Name: "data.sql.odd", Status: report.Fail, Detail: "got `x"})
	r.Add(report.Check{Name: "data.integrity", Status: report.Pass})
	r.Finish(t0.Add(time.Minute))

	text := SlackText(r)
	if !strings.Contains(text, "\n• `data.sql.no NULL 'emails'`: got 1, want 0") {
		t.Errorf("the failed check's name must be a code span:\n%s", text)
	}
	if !strings.Contains(text, "\n• `data.sql.odd`: got 'x") {
		t.Errorf("a backtick in a detail must not open a code span:\n%s", text)
	}
	if strings.Contains(text, "data.integrity") {
		t.Errorf("passed checks must not be listed:\n%s", text)
	}

	empty := report.New("app", "schedule", "v0.2.1", t0)
	empty.Finish(t0.Add(time.Minute))
	if text := SlackText(empty); !strings.Contains(text, "*FAIL*") || !strings.Contains(text, "\n• no checks ran") {
		t.Errorf("a drill with no checks must say so:\n%s", text)
	}
}

func TestTruncateKeepsCharactersWhole(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Errorf("short text changed: %q", got)
	}
	got := truncate(strings.Repeat("é", 10), 5) // 2 bytes each
	if !utf8.ValidString(got) || got != "éé…" {
		t.Errorf("truncate split a character: %q", got)
	}
}
