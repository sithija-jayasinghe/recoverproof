package drill

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// fakeLitestream writes a script that acts like litestream: "version"
// prints version, and "restore" runs body with $OUT set to the -o path.
// It counts restores in $calls.
func fakeLitestream(t *testing.T, version, body string) (bin, calls string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake litestream is a shell script")
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, "litestream")
	calls = filepath.Join(dir, "calls")
	script := `#!/bin/sh
case "$1" in
version) echo "` + version + `"; exit 0 ;;
restore)
  echo x >> "` + calls + `"
  while [ $# -gt 0 ]; do [ "$1" = "-o" ] && OUT="$2"; shift; done
` + body + `
  ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must be executable.
		t.Fatal(err)
	}
	return bin, calls
}

func restoreFrom(db string) string { return `  cp "` + db + `" "$OUT"; exit 0` }

func litestreamConfig(bin, url string) *config.Config {
	cfg := baseConfig("")
	cfg.Source = config.Source{Type: "sqlite", Litestream: &config.LitestreamSource{
		URL: url, Binary: bin, MaxSize: 1 << 30,
	}}
	if strings.HasPrefix(url, "s3://") {
		cfg.Source.Litestream.Region = "auto"
	}
	return cfg
}

func TestLitestreamDrillPasses(t *testing.T) {
	db := appDB(t, t.TempDir())
	bin, _ := fakeLitestream(t, "0.5.21", restoreFrom(db))

	r, sandboxRoot := runS3(t, litestreamConfig(bin, "file:///backups/app"), envWith(nil))
	if !r.Passed() {
		t.Fatalf("want PASS: %v", r.Errors)
	}
	for _, n := range []string{"precheck.litestream", "restore.litestream", "restore.sqlite_header", "restore.open", "data.integrity", "data.freshness"} {
		if c := check(t, r, n); c.Status != report.Pass {
			t.Errorf("%s: %s %q", n, c.Status, c.Detail)
		}
	}
	if !strings.HasPrefix(r.Source.RestoreTool, "litestream 0.5.21 (") || r.Source.Path != "file:///backups/app" {
		t.Errorf("unexpected source evidence: %+v", r.Source)
	}
	if r.Source.SHA256 != fileHash(t, db) {
		t.Error("the report hash must be the restored database's hash")
	}
	// A file replica needs no credentials, so there is no credentials check.
	for _, c := range r.Checks {
		if c.Name == "precheck.credentials" {
			t.Error("file replicas must not check credentials")
		}
	}
	if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
		t.Errorf("sandbox not cleaned up: %v", left)
	}
}

func TestLitestreamFailures(t *testing.T) {
	notSQLite := filepath.Join(t.TempDir(), "junk")
	if err := os.WriteFile(notSQLite, []byte(strings.Repeat("junk ", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	db := appDB(t, t.TempDir())
	tests := []struct {
		name, version, body, url string
		env                      func(string) string
		maxSize                  config.Size
		failed, detail           string
	}{
		{name: "too old", version: "0.3.13", body: restoreFrom(db), url: "file:///b",
			failed: "precheck.litestream", detail: "too old"},
		{name: "no backup", version: "0.5.21", body: `  echo "Error: no matching backup files available" >&2; exit 1`, url: "file:///b",
			failed: "restore.litestream", detail: "no matching backup files available"},
		{name: "not a sqlite file", version: "0.5.21", body: restoreFrom(notSQLite), url: "file:///b",
			failed: "restore.sqlite_header", detail: "SQLite header"},
		{name: "bigger than max_size", version: "0.5.21", body: restoreFrom(db), url: "file:///b", maxSize: 100,
			failed: "restore.litestream", detail: "more than max_size"},
		{name: "s3 without credentials", version: "0.5.21", body: restoreFrom(db), url: "s3://b/app", env: envWith(nil),
			failed: "precheck.credentials", detail: "set AWS_ACCESS_KEY_ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, calls := fakeLitestream(t, tt.version, tt.body)
			cfg := litestreamConfig(bin, tt.url)
			if tt.maxSize > 0 {
				cfg.Source.Litestream.MaxSize = tt.maxSize
			}
			env := tt.env
			if env == nil {
				env = goodEnv
			}
			r, sandboxRoot := runS3(t, cfg, env)
			if r.Passed() {
				t.Fatalf("drill should fail: %v", names(r))
			}
			c := check(t, r, tt.failed)
			if c.Status != report.Fail || !strings.Contains(c.Detail, tt.detail) {
				t.Errorf("%s: %s %q, want FAIL containing %q", tt.failed, c.Status, c.Detail, tt.detail)
			}
			if c := check(t, r, "data.integrity"); c.Status != report.Fail || !strings.HasPrefix(c.Detail, "not run") {
				t.Errorf("data.integrity should be recorded as not run, got %s %q", c.Status, c.Detail)
			}
			if tt.failed == "precheck.credentials" || tt.failed == "precheck.litestream" {
				if _, err := os.Stat(calls); err == nil {
					t.Error("litestream restore must not run after a failed precheck")
				}
			}
			if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
				t.Errorf("sandbox not cleaned up: %v", left)
			}
		})
	}
}

func TestLitestreamMissingProgram(t *testing.T) {
	cfg := litestreamConfig(filepath.Join(t.TempDir(), "no-such-litestream"), "file:///b")
	r, _ := runS3(t, cfg, goodEnv)
	want := "not found"
	if runtime.GOOS == "windows" {
		want = "not supported on Windows"
	}
	if c := check(t, r, "precheck.litestream"); c.Status != report.Fail || !strings.Contains(c.Detail, want) {
		t.Fatalf("precheck.litestream: %s %q, want FAIL containing %q", c.Status, c.Detail, want)
	}
}
