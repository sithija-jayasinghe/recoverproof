package drill

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// A bug must not end in silence: main sends no alert without a report.
func TestCrashIsAFailedDrill(t *testing.T) {
	for name, when := range map[string]func(sandboxes string) bool{
		"at the first check":     func(string) bool { return true },
		"with data in a sandbox": func(dir string) bool { entries, _ := os.ReadDir(dir); return len(entries) > 0 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := filesConfig(t, folder(t, goodDocs))
			cfg.Checks.SQL = []config.Assertion{{Name: "rows", Query: "SELECT count(*) FROM docs", Expect: number(2)}}
			dir := t.TempDir()
			armed, crashed := false, false
			var stack string
			r := Run(context.Background(), cfg, Options{
				TempDir: dir,
				Now: func() time.Time {
					if armed && !crashed && when(dir) {
						crashed = true
						panic("secret row")
					}
					armed = true
					return now
				},
				Crashed: func(b []byte) { stack = string(b) },
			})
			if !crashed || r.Passed() {
				t.Fatalf("crashed %v, passed %v", crashed, r.Passed())
			}
			if left, _ := os.ReadDir(dir); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
			seen := map[string]int{}
			for _, c := range r.Checks {
				seen[c.Name]++
			}
			for _, name := range []string{"drill.crashed", "data.integrity", "data.sql.rows", "files.documents.listed", "files.documents.min_files"} {
				if seen[name] != 1 || check(t, r, name).Status != report.Fail {
					t.Errorf("%s is there %d times, want one failure", name, seen[name])
				}
			}
			var b strings.Builder
			if err := r.WriteJSON(&b); err != nil || strings.Contains(b.String(), "secret row") {
				t.Errorf("the report must not have the reason: %v", err)
			}
			if !strings.Contains(stack, "executeSafely") || strings.Contains(stack, "secret row") {
				t.Errorf("unexpected stack:\n%s", stack)
			}
		})
	}
}

// What was checked before the crash keeps its result.
func TestCrashKeepsEarlierChecks(t *testing.T) {
	d := &run{cfg: filesConfig(t, t.TempDir()), r: report.New("d", "t", "v", now)}
	d.record("data.integrity", "data", 0, nil)
	d.opt.TempDir = t.TempDir()
	d.opt.Now = func() time.Time { panic("x") }
	d.executeSafely(context.Background())
	n := 0
	for _, c := range d.r.Checks {
		if c.Name == "data.integrity" {
			n++
		}
	}
	if n != 1 || check(t, d.r, "data.integrity").Status != report.Pass {
		t.Errorf("got %+v", d.r.Checks)
	}
}
