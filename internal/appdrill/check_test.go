package appdrill

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/dockertest"
	"github.com/sithija-jayasinghe/recoverproof/internal/probe"
)

// program builds Recoverproof the way releases do.
func program(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "recoverproof")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/recoverproof")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	return bin
}

// TestSealedNoticesAnOpenNetwork runs the same proof on networks that are
// not closed. A proof that cannot fail would be worth nothing.
func TestSealedNoticesAnOpenNetwork(t *testing.T) {
	dockertest.Require(t)
	ctx := context.Background()
	w := newWorld(t)
	p := w.project(t)
	bin := program(t)
	b, err := NewProber(ctx, p, bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Sealed(ctx); err != nil {
		t.Errorf("the drill's own network: %v", err)
	}

	id := dockertest.ID(t)
	image := dockertest.Image(t, id, "recoverproof", "../../cmd/recoverproof")
	look := func(network string) probe.Response {
		t.Helper()
		in, _ := json.Marshal(probe.Request{Sealed: true})
		cmd := exec.Command("docker", "run", "--rm", "-i", "--network", network, image, "/recoverproof", probe.Command)
		cmd.Stdin = bytes.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var r probe.Response
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %+v", network, r)
		return r
	}
	got := strings.Join(look("bridge").WaysOut, ", ")
	for _, want := range []string{"a route through a gateway", "the internet", "outside names"} {
		if !strings.Contains(got, want) {
			t.Errorf("an ordinary network: %q is missing from %q", want, got)
		}
	}
	if r := look("none"); r.SealChecked || r.Error == "" {
		t.Errorf("no network at all must not count as sealed: %+v", r)
	}

	// Internal, but with this machine at the gateway.
	dockertest.Run(t, "network", "create", "--internal", id)
	t.Cleanup(func() { dockertest.Run(t, "network", "rm", id) })
	_, subnet, err := net.ParseCIDR(dockertest.Run(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", id))
	if err != nil {
		t.Fatal(err)
	}
	if err := hostIsOff(subnet); err == nil || !strings.Contains(err.Error(), "reaches this machine") {
		t.Errorf("a plain internal network: got %v", err)
	}
}

func TestPagesOfARestoredApp(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	p := w.project(t)
	// No health check, and slow to answer: only the pages can tell.
	app := w.load(t, `services:
  web:
    image: ${IMAGE}
    environment: {GREETING: s3cr3t, SLOW_START: 2s, DATABASE: /app/data/db/notes.db}
    volumes: ["files:/app/data"]
volumes: {files: }
`, "web")
	b, err := NewProber(ctx, p, program(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Sealed(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := Start(ctx, w.engine, p, app, restored(t), nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	pages := []struct {
		smoke Smoke
		want  string
	}{
		{Smoke{Service: "web", Port: 8000, Path: "/health", Status: 200}, ""},
		{Smoke{Service: "web", Port: 8000, Path: "/notes/2?x=1", Status: 200, Contains: "second"}, ""},
		{Smoke{Service: "web", Port: 8000, Path: "/notes/2", Status: 200, Contains: "s3cr3t-not-there"}, "the page does not contain the expected text"},
		{Smoke{Service: "web", Port: 8000, Path: "/notes/99", Status: 200}, "got status 404, want 200"},
		{Smoke{Service: "web", Port: 9999, Path: "/", Status: 200}, "no answer: nothing is listening on that port"},
		{Smoke{Service: "db", Port: 80, Path: "/", Status: 200}, "no answer: no such service"},
	}
	var in []Smoke
	for _, x := range pages {
		in = append(in, x.smoke)
	}
	results, err := b.Pages(ctx, in, 6*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range pages {
		got := ""
		if results[i] != nil {
			got = results[i].Error()
		}
		if got != x.want {
			t.Errorf("%s: got %q, want %q", x.smoke.Path, got, x.want)
		}
	}
	// What was looked for is not left where others can read it.
	if out := dockertest.Run(t, "inspect", p.ID+"-recoverproof-probe-2"); strings.Contains(out, "second") || strings.Contains(out, "s3cr3t") {
		t.Error("docker inspect shows the text that the page should have")
	}
	if out := dockertest.Run(t, "logs", p.ID+"-recoverproof-probe-2"); strings.Contains(out, "second") || strings.Contains(out, "s3cr3t") {
		t.Errorf("the probe's log shows page text: %s", out)
	}

	if err := run.StillUp(ctx, p); err != nil {
		t.Errorf("the app is up: %v", err)
	}
	if _, err := b.Pages(ctx, []Smoke{{Service: "web", Port: 8000, Path: "/crash", Status: 200}}, 0); err != nil {
		t.Fatal(err)
	}
	if err := run.StillUp(ctx, p); err == nil || !strings.Contains(err.Error(), "service web stopped (exit code 7)") {
		t.Errorf("after a crash: got %v", err)
	}
}

func TestSmokeURL(t *testing.T) {
	ok := Smoke{Service: "web", Port: 8000, Path: "/a?b=c", Status: 200}
	if got, err := ok.URL(); err != nil || got != "http://web:8000/a?b=c" {
		t.Errorf("got %q, %v", got, err)
	}
	for name, change := range map[string]func(*Smoke){
		"no port":                  func(s *Smoke) { s.Port = 0 },
		"port too high":            func(s *Smoke) { s.Port = 70000 },
		"no status":                func(s *Smoke) { s.Status = 0 },
		"relative path":            func(s *Smoke) { s.Path = "health" },
		"empty path":               func(s *Smoke) { s.Path = "" },
		"another host":             func(s *Smoke) { s.Service = "me@evil" },
		"fragment":                 func(s *Smoke) { s.Path = "/a#b" },
		"control character":        func(s *Smoke) { s.Path = "/a\nb" },
		"header with a line break": func(s *Smoke) { s.Headers = map[string]string{"X": "a\r\nY: b"} },
		"header name":              func(s *Smoke) { s.Headers = map[string]string{"X Y": "a"} },
	} {
		s := ok
		change(&s)
		if got, err := s.URL(); err == nil {
			t.Errorf("%s: got %q, want an error", name, got)
		}
	}
}

func TestProbeNeedsAProgramThatRunsAlone(t *testing.T) {
	if err := runsAlone(strings.NewReader("#!/bin/sh")); err == nil {
		t.Error("a script must be refused")
	}
	if runtime.GOOS != "linux" {
		return
	}
	f, err := os.Open("/bin/sh")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = f.Close() }()
	if err := runsAlone(f); err == nil || !strings.Contains(err.Error(), "CGO_ENABLED=0") {
		t.Errorf("a program that needs libraries: got %v", err)
	}
}
