package drill

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// TestRealLitestreamFileReplica runs the real litestream program: it
// replicates a live database to a local file replica while rows are being
// written, stops, and then drills the replica. It is skipped when litestream
// is not installed (set RECOVERPROOF_TEST_LITESTREAM to its path, or put it
// in PATH). CI installs it and sets RECOVERPROOF_REQUIRE_LITESTREAM, which
// turns the skip into a failure.
func TestRealLitestreamFileReplica(t *testing.T) {
	bin := os.Getenv("RECOVERPROOF_TEST_LITESTREAM")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("litestream"); err != nil {
			if os.Getenv("RECOVERPROOF_REQUIRE_LITESTREAM") != "" {
				t.Fatal("litestream is required but not installed")
			}
			t.Skip("litestream is not installed")
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("not run on Windows")
	}
	dir := t.TempDir()
	live := filepath.Join(dir, "live.db")
	replica := filepath.Join(dir, "replica")

	// A live WAL-mode database with 300 rows.
	makeDB(t, live,
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE leads (id INTEGER PRIMARY KEY, email TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY, created_at TEXT NOT NULL)`,
		`INSERT INTO events (created_at) VALUES ('2026-12-21 11:00:00')`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 300)
		 INSERT INTO leads (email, created_at) SELECT 'lead' || i || '@example.test', '2026-12-21 10:00:00' FROM n`,
	)

	cfgPath := filepath.Join(dir, "litestream.yml")
	cfg := fmt.Sprintf("dbs:\n  - path: %q\n    replica:\n      url: %q\n", live, "file://"+replica)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "replicate", "-config", cfgPath) // #nosec G204 -- test runs the installed litestream.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir}
	if out, err := os.Create(filepath.Join(dir, "replicate.log")); err == nil {
		cmd.Stdout, cmd.Stderr = out, out
		defer func() { _ = out.Close() }()
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Signal(os.Interrupt)
			_ = cmd.Wait()
		}
	}
	defer stop()

	// Write while replication runs, so the replica has more than a snapshot.
	time.Sleep(2 * time.Second)
	u := url.URL{Scheme: "file", Path: live}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := db.Exec(`INSERT INTO leads (email, created_at) VALUES (?, '2026-12-21 11:00:00')`, fmt.Sprintf("late%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	// Default sync interval is 1s; give it time to ship the last changes.
	time.Sleep(4 * time.Second)
	stop()

	c := baseConfig("")
	c.Source = config.Source{Type: "sqlite", Litestream: &config.LitestreamSource{
		URL: "file://" + replica, Binary: bin, MaxSize: 1 << 30,
	}}
	c.Checks.ForeignKeys = false
	c.Checks.MinRows = map[string]int64{"leads": 320}
	c.Checks.SQL = []config.Assertion{{
		Name:   "late rows were replicated",
		Query:  "SELECT count(*) FROM leads WHERE email LIKE 'late%'",
		Expect: config.Scalar{Set: true, IsInt: true, Int: 20},
	}}

	r, sandboxRoot := runS3(t, c, envWith(nil))
	if !r.Passed() {
		log, _ := os.ReadFile(filepath.Join(dir, "replicate.log"))
		t.Fatalf("real litestream drill failed: %v\nreplicate log:\n%s", r.Errors, log)
	}
	if c := check(t, r, "restore.litestream"); c.Status != report.Pass {
		t.Fatalf("restore.litestream: %s", c.Detail)
	}
	t.Logf("restored with %s, sha256 %s", r.Source.RestoreTool, r.Source.SHA256)
	if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
		t.Errorf("sandbox not cleaned up: %v", left)
	}
}
