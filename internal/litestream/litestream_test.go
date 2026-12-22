package litestream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeTool writes a shell script that behaves like litestream. restoreBody
// runs for "restore"; $OUT is the -o path and $CFG the -config path.
func fakeTool(t *testing.T, version, restoreBody string) (bin, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake litestream is a shell script")
	}
	dir = t.TempDir()
	bin = filepath.Join(dir, "litestream")
	script := `#!/bin/sh
LOG="` + dir + `"
case "$1" in
version) echo "` + version + `"; exit 0 ;;
restore)
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      -o) OUT="$2"; shift ;;
      -config) CFG="$2"; shift ;;
    esac
    shift
  done
  env > "$LOG/env.txt"
  cp "$CFG" "$LOG/config.txt"
` + restoreBody + `
  ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must be executable.
		t.Fatal(err)
	}
	return bin, dir
}

const copyFixture = `  printf 'SQLite format 3' > "$OUT"; exit 0`

func TestFindChecksVersion(t *testing.T) {
	ctx := context.Background()
	for _, v := range []string{"0.5.21", "v0.5.21", "litestream v0.6.0"} {
		bin, _ := fakeTool(t, v, copyFixture)
		tool, err := Find(ctx, bin)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if tool.Path != bin || !strings.HasPrefix(tool.String(), "litestream 0.") {
			t.Errorf("%q: unexpected tool %+v", v, tool)
		}
	}
	old, _ := fakeTool(t, "v0.3.13", copyFixture)
	if _, err := Find(ctx, old); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("0.3.13 should be refused as too old, got %v", err)
	}
	junk, _ := fakeTool(t, "development build", copyFixture)
	if _, err := Find(ctx, junk); err == nil || !strings.Contains(err.Error(), "cannot read the litestream version") {
		t.Errorf("an unreadable version must fail, got %v", err)
	}
	if _, err := Find(ctx, filepath.Join(t.TempDir(), "nope")); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a missing program must fail, got %v", err)
	}
}

func TestFindRefusesWindows(t *testing.T) {
	bin, _ := fakeTool(t, "0.5.21", copyFixture)
	defer func(old string) { goos = old }(goos)

	goos = "windows"
	if _, err := Find(context.Background(), bin); !errors.Is(err, ErrWindows) {
		t.Fatalf("on Windows Find must fail with ErrWindows, got %v", err)
	}
	if !strings.Contains(ErrWindows.Error(), "Windows") {
		t.Errorf("the error must name Windows: %q", ErrWindows)
	}
	for _, sys := range []string{"linux", "darwin"} {
		goos = sys
		if _, err := Find(context.Background(), bin); err != nil {
			t.Errorf("on %s Find must work, got %v", sys, err)
		}
	}
}

func TestRestorePassesOnlyAllowlistedEnv(t *testing.T) {
	bin, log := fakeTool(t, "0.5.21", copyFixture)
	t.Setenv("LITESTREAM_ACCESS_KEY_ID", "should-not-pass")
	t.Setenv("GITHUB_TOKEN", "should-not-pass-either")
	t.Setenv("AWS_PROFILE", "personal")

	tool, err := Find(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	out := filepath.Join(work, "restored.db")
	r := Replica{URL: "s3://backups/app", Endpoint: "https://acc.r2.cloudflarestorage.com", Region: "auto"}
	creds := Credentials{AccessKeyID: "AKID", SecretAccessKey: "s3cr3t", SessionToken: "tok"}
	if err := tool.Restore(context.Background(), r, creds, work, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal("restored file missing")
	}

	env, _ := os.ReadFile(filepath.Join(log, "env.txt"))
	for _, want := range []string{"AWS_ACCESS_KEY_ID=AKID", "AWS_SECRET_ACCESS_KEY=s3cr3t", "AWS_SESSION_TOKEN=tok", "AWS_EC2_METADATA_DISABLED=true", "HOME=" + work} {
		if !strings.Contains(string(env), want) {
			t.Errorf("child env missing %q", want)
		}
	}
	for _, leak := range []string{"should-not-pass", "AWS_PROFILE", "GITHUB_TOKEN"} {
		if strings.Contains(string(env), leak) {
			t.Errorf("child env leaked %q", leak)
		}
	}

	cfg, _ := os.ReadFile(filepath.Join(log, "config.txt"))
	for _, want := range []string{`url: "s3://backups/app"`, `endpoint: "https://acc.r2.cloudflarestorage.com"`, `region: "auto"`} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config missing %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(string(cfg), "s3cr3t") || strings.Contains(string(cfg), "AKID") {
		t.Error("credentials must never be written to the config file")
	}
}

func TestFileReplicaGetsNoCredentials(t *testing.T) {
	bin, log := fakeTool(t, "0.5.21", copyFixture)
	tool, _ := Find(context.Background(), bin)
	work := t.TempDir()
	if err := tool.Restore(context.Background(), Replica{URL: "file:///backups/app"}, Credentials{}, work, filepath.Join(work, "r.db")); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(log, "env.txt"))
	if strings.Contains(string(env), "AWS_ACCESS_KEY_ID") {
		t.Error("a file replica must not get credentials")
	}
}

func TestRestoreFailures(t *testing.T) {
	tests := []struct {
		name, body, want string
		timeout          time.Duration
	}{
		{"no backup", `  echo "Error: no matching backup files available: cannot calc restore plan" >&2; exit 1`, "no matching backup files available", 0},
		{"silent failure", `  exit 3`, "exit status 3", 0},
		{"success without a file", `  exit 0`, "wrote no database", 0},
		{"hangs", `  sleep 30; exit 0`, "stopped", 300 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, _ := fakeTool(t, "0.5.21", tt.body)
			tool, err := Find(context.Background(), bin)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			work := t.TempDir()
			err = tool.Restore(ctx, Replica{URL: "file:///x"}, Credentials{}, work, filepath.Join(work, "r.db"))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestCappedBufferKeepsTail(t *testing.T) {
	var b cappedBuffer
	_, _ = b.Write([]byte(strings.Repeat("x", outputCap)))
	_, _ = b.Write([]byte("\nError: the real reason\n"))
	if len(b.String()) > outputCap || lastLine(b.String()) != "the real reason" {
		t.Fatalf("len %d, last line %q", len(b.String()), lastLine(b.String()))
	}
}
