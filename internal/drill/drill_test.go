package drill

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// now is the fixed "current time" for drills in these tests.
var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// makeDB creates a SQLite database at path by running stmts.
func makeDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	u := fileURI(filepath.ToSlash(path))
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1) // so PRAGMAs apply to every statement
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// appDB is a small app database: leads, clicks with a foreign key, events
// whose newest row is one hour before now.
func appDB(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "app.db")
	makeDB(t, p,
		`CREATE TABLE leads (id INTEGER PRIMARY KEY, email TEXT NOT NULL)`,
		`CREATE TABLE clicks (id INTEGER PRIMARY KEY, lead_id INTEGER REFERENCES leads(id))`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY, created_at TEXT NOT NULL)`,
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)`,
		`INSERT INTO leads (email) VALUES ('a@example.com'), ('b@example.com'), ('secret-person@example.com')`,
		`INSERT INTO clicks (lead_id) VALUES (1), (2)`,
		`INSERT INTO events (created_at) VALUES ('2026-12-20 09:00:00'), ('2026-12-21 11:00:00')`,
		`INSERT INTO meta VALUES ('schema', 'v12')`,
	)
	return p
}

func baseConfig(path string) *config.Config {
	return &config.Config{
		Drill:   "test-drill",
		Source:  config.Source{Type: "sqlite", Path: path},
		Timeout: config.Duration(time.Minute),
		Checks: config.Checks{
			ForeignKeys: true,
			MinRows:     map[string]config.Whole{"leads": 3, "clicks": 1},
			Freshness:   &config.Freshness{Query: "SELECT MAX(created_at) FROM events", MaxAge: config.Duration(24 * time.Hour)},
			SQL: []config.Assertion{
				{Name: "no orphan clicks", Query: "SELECT count(*) FROM clicks WHERE lead_id NOT IN (SELECT id FROM leads)", Expect: config.Scalar{Set: true, IsInt: true, Int: 0}},
				{Name: "schema version", Query: "SELECT value FROM meta WHERE key = 'schema'", Expect: config.Scalar{Set: true, String: "v12"}},
			},
			RestoreTimeTarget: config.Duration(time.Hour),
		},
	}
}

func runDrill(t *testing.T, cfg *config.Config) (*report.Report, string) {
	t.Helper()
	sandboxRoot := t.TempDir()
	r := Run(context.Background(), cfg, Options{Version: "test", Trigger: "test", Now: func() time.Time { return now }, TempDir: sandboxRoot})
	return r, sandboxRoot
}

func check(t *testing.T, r *report.Report, name string) report.Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not in report; have %v", name, names(r))
	return report.Check{}
}

func names(r *report.Report) []string {
	var n []string
	for _, c := range r.Checks {
		n = append(n, c.Name+"="+string(c.Status))
	}
	return n
}

func fileHash(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestDrillPasses(t *testing.T) {
	dir := t.TempDir()
	src := appDB(t, dir)
	before := fileHash(t, src)

	r, sandboxRoot := runDrill(t, baseConfig(src))
	if !r.Passed() {
		t.Fatalf("want PASS, got %s: %v", r.Status, r.Errors)
	}
	// Every configured check is in the report.
	want := []string{
		"precheck.file", "precheck.sqlite_header", "precheck.sidecar_files",
		"restore.copy", "restore.open", "restore.time_target",
		"data.integrity", "data.foreign_keys", "data.min_rows.clicks", "data.min_rows.leads",
		"data.freshness", "data.sql.no orphan clicks", "data.sql.schema version",
	}
	for _, n := range want {
		check(t, r, n)
	}
	if len(r.Checks) != len(want) {
		t.Errorf("got %d checks, want %d: %v", len(r.Checks), len(want), names(r))
	}

	// Evidence.
	if r.Source.SHA256 != before {
		t.Errorf("report hash %s, file hash %s", r.Source.SHA256, before)
	}
	if r.Recovery.NewestDataAt != "2026-12-21 11:00:00 UTC" || *r.Recovery.DataAgeSeconds != 3600 || !*r.Recovery.RPOMet {
		t.Errorf("unexpected RPO evidence: %+v", r.Recovery)
	}
	if r.Recovery.RTOMet == nil || !*r.Recovery.RTOMet {
		t.Errorf("RTO should be met: %+v", r.Recovery)
	}

	// The backup is untouched: same bytes, and SQLite left nothing beside it.
	if after := fileHash(t, src); after != before {
		t.Error("the backup file changed during the drill")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("files appeared beside the backup: %v", entries)
	}
	// The sandbox is removed.
	if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
		t.Errorf("sandbox not cleaned up: %v", left)
	}
}

func TestPrecheckFailures(t *testing.T) {
	dir := t.TempDir()
	notSQLite := filepath.Join(dir, "notes.db")
	if err := os.WriteFile(notSQLite, []byte(strings.Repeat("hello ", 50)), 0o600); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(dir, "tiny.db")
	if err := os.WriteFile(tiny, []byte("SQLite"), 0o600); err != nil {
		t.Fatal(err)
	}
	withWAL := appDB(t, t.TempDir())
	if err := os.WriteFile(withWAL+"-wal", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, path, failed, detail string
	}{
		{"missing file", filepath.Join(dir, "nope.db"), "precheck.file", "not found"},
		{"directory", dir, "precheck.file", "not a regular file"},
		{"too small", tiny, "precheck.file", "too small"},
		{"not sqlite", notSQLite, "precheck.sqlite_header", "SQLite header"},
		{"wal beside backup", withWAL, "precheck.sidecar_files", "app.db-wal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := runDrill(t, baseConfig(tt.path))
			if r.Passed() {
				t.Fatal("drill should fail")
			}
			c := check(t, r, tt.failed)
			if c.Status != report.Fail || !strings.Contains(c.Detail, tt.detail) {
				t.Errorf("%s: %s %q, want FAIL containing %q", tt.failed, c.Status, c.Detail, tt.detail)
			}
			// Configured checks still appear, as failures.
			if c := check(t, r, "data.integrity"); c.Status != report.Fail || !strings.HasPrefix(c.Detail, "not run") {
				t.Errorf("data.integrity should be recorded as not run, got %s %q", c.Status, c.Detail)
			}
			check(t, r, "data.sql.schema version")
		})
	}
}

func TestCorruptDatabaseFails(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.db")
	stmts := []string{"PRAGMA page_size=4096", "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)", "CREATE INDEX t_v ON t(v)"}
	for i := 0; i < 400; i++ {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO t (v) VALUES ('%s')", strings.Repeat(fmt.Sprint(i%10), 100)))
	}
	makeDB(t, p, stmts...)

	// Overwrite the b-tree header at the start of page 3 with garbage.
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte(strings.Repeat("\xff", 64)), 2*4096); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	cfg := &config.Config{Drill: "corrupt", Source: config.Source{Type: "sqlite", Path: p}, Timeout: config.Duration(time.Minute)}
	r, _ := runDrill(t, cfg)
	if r.Passed() {
		t.Fatalf("a corrupt database must fail: %v", names(r))
	}
	open, integ := check(t, r, "restore.open"), check(t, r, "data.integrity")
	if open.Status == report.Pass && integ.Status == report.Pass {
		t.Fatal("either opening or the integrity check must fail")
	}
}

func TestDataCheckFailures(t *testing.T) {
	tests := []struct {
		name   string
		setup  []string
		modify func(*config.Config)
		failed string
		detail string
	}{
		{
			name:   "too few rows",
			modify: func(c *config.Config) { c.Checks.MinRows = map[string]config.Whole{"leads": 10} },
			failed: "data.min_rows.leads", detail: "3 row(s), want at least 10",
		},
		{
			name:   "missing table",
			modify: func(c *config.Config) { c.Checks.MinRows = map[string]config.Whole{"orders": 1} },
			failed: "data.min_rows.orders", detail: "no such table",
		},
		{
			name:   "stale data",
			modify: func(c *config.Config) { c.Checks.Freshness.MaxAge = config.Duration(30 * time.Minute) },
			failed: "data.freshness", detail: "1h0m0s old, target 30m0s",
		},
		{
			name:   "future data",
			setup:  []string{`INSERT INTO events (created_at) VALUES ('2026-12-22 12:00:00')`},
			failed: "data.freshness", detail: "in the future",
		},
		{
			name:   "empty table gives NULL",
			setup:  []string{`DELETE FROM events`},
			failed: "data.freshness", detail: "NULL",
		},
		{
			name:   "unparseable timestamp",
			setup:  []string{`INSERT INTO events (created_at) VALUES ('yesterday')`},
			modify: func(c *config.Config) { c.Checks.Freshness.Query = "SELECT created_at FROM events WHERE id = 3" },
			failed: "data.freshness", detail: "not a recognised timestamp",
		},
		{
			name:   "foreign key broken",
			setup:  []string{`PRAGMA foreign_keys=OFF`, `INSERT INTO clicks (lead_id) VALUES (99)`},
			failed: "data.foreign_keys", detail: "1 row(s) break foreign keys, in tables: clicks",
		},
		{
			name: "sql number mismatch",
			modify: func(c *config.Config) {
				c.Checks.SQL = []config.Assertion{{Name: "n", Query: "SELECT count(*) FROM clicks", Expect: config.Scalar{Set: true, IsInt: true, Int: 0}}}
			},
			failed: "data.sql.n", detail: "got 2, want 0",
		},
		{
			name: "sql many rows",
			modify: func(c *config.Config) {
				c.Checks.SQL = []config.Assertion{{Name: "n", Query: "SELECT id FROM leads", Expect: config.Scalar{Set: true, IsInt: true, Int: 1}}}
			},
			failed: "data.sql.n", detail: "more than one row",
		},
		{
			name: "sql cannot write",
			modify: func(c *config.Config) {
				c.Checks.SQL = []config.Assertion{{Name: "w", Query: "DELETE FROM leads RETURNING 1", Expect: config.Scalar{Set: true, IsInt: true, Int: 1}}}
			},
			failed: "data.sql.w", detail: "not authorized",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := appDB(t, t.TempDir())
			if len(tt.setup) > 0 {
				makeDB(t, src, tt.setup...)
			}
			cfg := baseConfig(src)
			if tt.modify != nil {
				tt.modify(cfg)
			}
			before := fileHash(t, src)
			r, _ := runDrill(t, cfg)
			if r.Passed() {
				t.Fatalf("drill should fail: %v", names(r))
			}
			c := check(t, r, tt.failed)
			if c.Status != report.Fail || !strings.Contains(strings.ToLower(c.Detail), strings.ToLower(tt.detail)) {
				t.Errorf("%s: %s %q, want FAIL containing %q", tt.failed, c.Status, c.Detail, tt.detail)
			}
			if fileHash(t, src) != before {
				t.Error("the backup file changed during the drill")
			}
		})
	}
}

func TestTextResultsAreNotShown(t *testing.T) {
	src := appDB(t, t.TempDir())
	cfg := baseConfig(src)
	cfg.Checks.SQL = []config.Assertion{{Name: "who", Query: "SELECT email FROM leads WHERE id = 3", Expect: config.Scalar{Set: true, String: "nobody"}}}
	r, _ := runDrill(t, cfg)
	var buf strings.Builder
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "secret-person") {
		t.Fatal("row data leaked into the report")
	}
	if c := check(t, r, "data.sql.who"); c.Status != report.Fail {
		t.Fatal("mismatch should fail")
	}
}

func TestRestoreTimeTarget(t *testing.T) {
	src := appDB(t, t.TempDir())
	cfg := baseConfig(src)
	cfg.Checks.RestoreTimeTarget = config.Duration(time.Second)
	// A clock that moves 10 seconds every time it is read.
	tick := now
	clock := func() time.Time { tick = tick.Add(10 * time.Second); return tick }
	r := Run(context.Background(), cfg, Options{Trigger: "test", Now: clock, TempDir: t.TempDir()})
	c := check(t, r, "restore.time_target")
	if c.Status != report.Fail || !strings.Contains(c.Detail, "target 1s") {
		t.Fatalf("restore.time_target: %s %q", c.Status, c.Detail)
	}
	if r.Recovery.RTOMet == nil || *r.Recovery.RTOMet {
		t.Fatal("rto_met should be false")
	}
}

func TestTimeoutFailsClosed(t *testing.T) {
	src := appDB(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sandboxRoot := t.TempDir()
	r := Run(ctx, baseConfig(src), Options{Trigger: "test", Now: func() time.Time { return now }, TempDir: sandboxRoot})
	if r.Passed() {
		t.Fatalf("a cancelled drill must fail: %v", names(r))
	}
	if c := check(t, r, "restore.copy"); c.Status != report.Fail || !strings.Contains(c.Detail, "context canceled") {
		t.Errorf("restore.copy: %s %q, want FAIL from the cancelled context", c.Status, c.Detail)
	}
	if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
		t.Errorf("sandbox not cleaned up after cancel: %v", left)
	}
}

func TestParseTimestamp(t *testing.T) {
	want := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	ok := []any{
		"2026-12-21 10:30:00",
		"2026-12-21T10:30:00Z",
		"2026-12-21T12:30:00+02:00",
		"2026-12-21T10:30:00",
		[]byte("2026-12-21 10:30:00.000"),
		int64(want.Unix()),
		want.UnixMilli(),
		float64(want.Unix()),
		want.In(time.FixedZone("X", 3600)),
	}
	for _, v := range ok {
		got, err := parseTimestamp(v)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseTimestamp(%#v) = %v, %v; want %v", v, got, err, want)
		}
	}
	for _, v := range []any{nil, "soon", "", true} {
		if _, err := parseTimestamp(v); err == nil {
			t.Errorf("parseTimestamp(%#v) should fail", v)
		}
	}
}

func TestFileURI(t *testing.T) {
	for path, want := range map[string]string{
		"/tmp/a b/x.db":       "file:///tmp/a%20b/x.db",
		"/tmp/50%?#.db":       "file:///tmp/50%25%3F%23.db",
		"C:/Users/me/x.db":    "file:C:/Users/me/x.db",
		"C:/a b/50%?#.db":     "file:C:/a%20b/50%25%3F%23.db",
		"//server/share/x.db": "file:////server/share/x.db",
	} {
		if got := fileURI(path).String(); got != want {
			t.Errorf("fileURI(%q) = %s, want %s", path, got, want)
		}
	}
}

func TestQuoteIdent(t *testing.T) {
	if got := quoteIdent(`a"b`); got != `"a""b"` {
		t.Fatalf("quoteIdent = %s", got)
	}
}
