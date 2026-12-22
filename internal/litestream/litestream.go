// Package litestream restores a Litestream replica by running the
// litestream program that the user installed.
//
// Recoverproof does not read Litestream's backup format itself. It writes a
// small config file with no secrets in it, runs `litestream restore` with an
// allowlisted environment, and checks the result like any other restore.
package litestream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// MinVersion is the oldest Litestream this package supports (0.5 reads
// both the LTX format and older 0.3 backups).
var MinVersion = [3]int{0, 5, 0}

// dbKey is the database path written in the generated config. It is only a
// name that links the restore command to the replica; nothing is read or
// written there.
const dbKey = "/recoverproof/source.db"

// Replica says where the Litestream backup is.
type Replica struct {
	// URL is s3://bucket/path or file:///absolute/path.
	URL string
	// Endpoint and Region are for S3-compatible providers.
	Endpoint string
	Region   string
}

// Credentials for an s3:// replica. Empty for file://.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// Tool is a located litestream program.
type Tool struct {
	Path    string
	Version string
}

// String describes the tool for reports.
func (t Tool) String() string { return "litestream " + t.Version + " (" + t.Path + ")" }

// goos is the operating system Recoverproof runs on; a variable so tests can
// check the Windows refusal on any system.
var goos = runtime.GOOS

// ErrWindows is returned on Windows, which Litestream does not support.
var ErrWindows = errors.New("litestream publishes no Windows build, so Litestream sources are not supported on Windows; run the drill on Linux or macOS, for example in WSL")

var versionRe = regexp.MustCompile(`v?(\d+)\.(\d+)\.(\d+)`)

// Find locates the program (a path, or a name looked up in PATH) and checks
// its version. It fails on Windows, where Litestream does not run.
func Find(ctx context.Context, binary string) (Tool, error) {
	if goos == "windows" {
		return Tool{}, ErrWindows
	}
	if binary == "" {
		binary = "litestream"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return Tool{}, fmt.Errorf("litestream program not found (%s); install it from https://litestream.io/install/ or set source.litestream.binary", binary)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version") // #nosec G204 -- the program is the user's configured litestream.
	cmd.Env = baseEnv(os.TempDir())
	out, err := cmd.Output()
	if err != nil {
		return Tool{}, fmt.Errorf("cannot run %s version: %v", path, err)
	}
	m := versionRe.FindStringSubmatch(string(out))
	if m == nil {
		return Tool{}, fmt.Errorf("cannot read the litestream version from %q", strings.TrimSpace(firstLine(string(out))))
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	version := fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
	if less(v, MinVersion) {
		return Tool{}, fmt.Errorf("litestream %s is too old; %d.%d.%d or newer is required", version, MinVersion[0], MinVersion[1], MinVersion[2])
	}
	return Tool{Path: path, Version: version}, nil
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// Restore restores the replica into out, which must not exist. dir is a
// private directory for the generated config. Output is capped and only its
// last line is used in errors.
func (t Tool) Restore(ctx context.Context, r Replica, creds Credentials, dir, out string) error {
	cfgPath := filepath.Join(dir, "litestream.yml")
	if err := os.WriteFile(cfgPath, []byte(configYAML(r)), 0o600); err != nil {
		return fmt.Errorf("cannot write litestream config: %w", err)
	}
	cmd := exec.CommandContext(ctx, t.Path, // #nosec G204 -- fixed arguments; the program is the user's litestream.
		"restore", "-config", cfgPath, "-no-expand-env", "-o", out, dbKey)
	cmd.Env = childEnv(dir, creds)
	var buf cappedBuffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("litestream restore stopped: %w", ctx.Err())
	}
	if err != nil {
		msg := lastLine(buf.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("litestream restore failed: %s", truncate(msg, 300))
	}
	if _, err := os.Stat(out); err != nil {
		return errors.New("litestream restore reported success but wrote no database")
	}
	return nil
}

// configYAML is the generated Litestream config. It never holds
// credentials: those reach litestream through its environment.
func configYAML(r Replica) string {
	var b strings.Builder
	b.WriteString("dbs:\n")
	b.WriteString("  - path: " + quote(dbKey) + "\n")
	b.WriteString("    replica:\n")
	b.WriteString("      url: " + quote(r.URL) + "\n")
	if r.Endpoint != "" {
		b.WriteString("      endpoint: " + quote(r.Endpoint) + "\n")
	}
	if r.Region != "" {
		b.WriteString("      region: " + quote(r.Region) + "\n")
	}
	return b.String()
}

// quote writes a YAML double-quoted string.
func quote(s string) string { return strconv.Quote(s) }

// baseEnv is the environment every litestream run gets: a minimal PATH, a
// private home so no ~/.aws files are read, and no cloud metadata lookups.
func baseEnv(home string) []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"USERPROFILE=" + home,
		"AWS_EC2_METADATA_DISABLED=true",
		"AWS_CONFIG_FILE=" + os.DevNull,
		"AWS_SHARED_CREDENTIALS_FILE=" + os.DevNull,
	}
}

// childEnv adds only the credentials Recoverproof read itself. Nothing else
// from the user's environment (other keys, LITESTREAM_* variables, proxies
// of other tools) is passed on.
func childEnv(home string, c Credentials) []string {
	env := baseEnv(home)
	if c.AccessKeyID != "" {
		env = append(env, "AWS_ACCESS_KEY_ID="+c.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+c.SecretAccessKey)
	}
	if c.SessionToken != "" {
		env = append(env, "AWS_SESSION_TOKEN="+c.SessionToken)
	}
	return env
}

// cappedBuffer keeps the last 64 KiB written to it.
type cappedBuffer struct{ b bytes.Buffer }

const outputCap = 64 << 10

func (c *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	c.b.Write(p)
	if c.b.Len() > outputCap {
		keep := c.b.Bytes()[c.b.Len()-outputCap:]
		c.b = *bytes.NewBuffer(append([]byte(nil), keep...))
	}
	return n, nil
}

func (c *cappedBuffer) String() string { return c.b.String() }

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return strings.TrimPrefix(l, "Error: ")
		}
	}
	return ""
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
