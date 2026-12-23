package drill

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	sandboxPrefix = "recoverproof-sandbox-"
	// expiryFile holds the time after which the drill that made the sandbox
	// cannot be running any more.
	expiryFile = "expires"
	// expiryMargin covers what a drill does after its timeout.
	expiryMargin = time.Hour
)

// removeAll is replaced in tests.
var removeAll = os.RemoveAll

// newSandbox makes a private directory for a drill that ends by deadline.
func newSandbox(tempDir string, deadline time.Time) (string, error) {
	dir, err := os.MkdirTemp(tempDir, sandboxPrefix)
	if err != nil {
		return "", err
	}
	expires := deadline.Add(expiryMargin).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(dir, expiryFile), []byte(expires), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// sweepSandboxes removes sandboxes left by drills that were killed before
// they could clean up. It only touches directories with the sandbox name and
// a readable expiry time in the past, so a drill that is still running, or
// anything else in the temp directory, is left alone. It is best effort: a
// leftover from another user, for example, cannot be removed.
func sweepSandboxes(tempDir string, now time.Time) {
	if tempDir == "" {
		tempDir = os.TempDir()
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), sandboxPrefix) {
			continue
		}
		dir := filepath.Join(tempDir, e.Name())
		if expired(filepath.Join(dir, expiryFile), now) {
			_ = os.RemoveAll(dir)
		}
	}
}

// expired reports whether the expiry file at path holds a time before now.
func expired(path string, now time.Time) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 64 {
		return false
	}
	b, err := os.ReadFile(path) // #nosec G304 -- a small regular file in a sandbox directory.
	if err != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339, string(b))
	return err == nil && now.After(t)
}
