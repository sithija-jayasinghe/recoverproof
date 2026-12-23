// Package dockertest helps tests that need a real Docker Engine.
package dockertest

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Require skips where the test cannot run. CI sets
// RECOVERPROOF_REQUIRE_DOCKER, which turns the skip into a failure.
func Require(t testing.TB) {
	t.Helper()
	why := ""
	if runtime.GOOS != "linux" {
		why = "app drills are for Linux"
	} else if out, err := exec.Command("docker", "version", "-f", "{{.Server.Version}}").CombinedOutput(); err != nil {
		why = "docker is not usable: " + strings.TrimSpace(string(out)+" "+err.Error())
	} else {
		t.Logf("Docker Engine %s", bytes.TrimSpace(out))
		takeTurns(t)
		return
	}
	if os.Getenv("RECOVERPROOF_REQUIRE_DOCKER") != "" {
		t.Fatal(why)
	}
	t.Skip(why)
}

var (
	turn    sync.Mutex
	holders int
	lock    net.Listener
)

// takeTurns makes tests in different packages, which go test runs at the same
// time, use Docker one after the other. They share one engine, and a drill
// sweeps up what it finds expired, whoever made it. Holding a port works
// between processes, and is let go of even when a test crashes.
func takeTurns(t testing.TB) {
	t.Helper()
	turn.Lock()
	defer turn.Unlock()
	for holders == 0 {
		l, err := net.Listen("tcp", "127.0.0.1:47391")
		if err == nil {
			lock = l
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	holders++
	t.Cleanup(func() {
		turn.Lock()
		defer turn.Unlock()
		if holders--; holders == 0 {
			_ = lock.Close()
		}
	})
}

// Run runs docker and returns what it printed, trimmed.
func Run(t testing.TB, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("docker", args...) // #nosec G204 -- only used in tests.
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// ID returns a name that no other test uses.
func ID(t testing.TB) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "recoverproof-test-" + hex.EncodeToString(b)
}

// Image builds the Go program in dir and imports an image that holds it, as
// /name, and nothing else. Nothing is pulled from a registry. changes are
// Dockerfile instructions, such as "USER 1000".
func Image(t testing.TB, id, name, dir string, changes ...string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-trimpath", "-o", bin, dir) // #nosec G204 -- only used in tests.
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v: %s", dir, err, out)
	}
	data, err := os.ReadFile(bin) // #nosec G304 -- the file was just built.
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	image := id + ":" + name
	args := []string{"import"}
	for _, c := range changes {
		args = append(args, "--change", c)
	}
	cmd := exec.Command("docker", append(args, "-", image)...) // #nosec G204 -- only used in tests.
	cmd.Stdin = &archive
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker import: %v: %s", err, out)
	}
	t.Cleanup(func() { Run(t, "image", "rm", "-f", image) })
	return image
}
