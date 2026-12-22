package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// FuzzSlackText checks that no check name, detail or backup path can add
// Slack markup: the message never holds < or > (mentions, links), and
// every code span is closed.
func FuzzSlackText(f *testing.F) {
	f.Add("data.sql.<!channel>", "want <2 & >0", "s3://b/`x`.db")
	f.Add("data.sql.no NULL emails", "got 1, want 0", "")
	f.Add("x`y", "<https://evil.example|click>", "<@U123>")
	f.Fuzz(func(t *testing.T, name, detail, path string) {
		t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
		r := report.New("app", "schedule", "test", t0)
		r.Source.Path = path
		r.Add(report.Check{Name: name, Status: report.Fail, Detail: detail})
		r.Finish(t0.Add(time.Minute))

		text := SlackText(r)
		if strings.ContainsAny(text, "<>") {
			t.Fatalf("Slack text holds < or >:\n%s", text)
		}
		if strings.Count(text, "`")%2 != 0 {
			t.Fatalf("Slack text has an unclosed code span:\n%s", text)
		}
		if utf8.ValidString(name) && utf8.ValidString(detail) && utf8.ValidString(path) && !utf8.ValidString(text) {
			t.Fatalf("Slack text is not valid UTF-8:\n%q", text)
		}
	})
}
