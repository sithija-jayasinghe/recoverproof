package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// minMajor is the first Docker Engine with the "isolated" gateway mode.
const minMajor = 28

// Engine is a local Docker Engine that can run app drills.
type Engine struct {
	// Host is the engine's address, such as unix:///var/run/docker.sock.
	Host string
	// Version is the engine's version.
	Version string

	// DataDir is where the engine keeps the volumes of every live app.
	DataDir string

	program string
	env     []string
	// cpus is how many processors the engine has.
	cpus int
	// dir is a private directory for short-lived files.
	dir string
}

// String describes the engine for reports.
func (e *Engine) String() string { return "docker " + e.Version + " (" + e.Host + ")" }

// Find locates Docker and refuses an engine whose isolation has not been
// proven, or that is not on this machine. dir is a private directory: it
// stands in for the user's Docker settings, which could otherwise add proxy
// addresses or other values to the drill's containers.
func Find(ctx context.Context, dir string) (*Engine, error) {
	return find(ctx, dir, "docker", runtime.GOOS)
}

func find(ctx context.Context, dir, program, goos string) (*Engine, error) {
	if goos != "linux" {
		return nil, fmt.Errorf("app drills need Docker Engine on Linux (this is %s)", goos)
	}
	path, err := exec.LookPath(program)
	if err != nil {
		return nil, errors.New("the docker program was not found; app drills need Docker Engine 28 or newer")
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, err
	}

	// Which engine the user's own settings point at. This is the only
	// command that sees them; every later one gets the answer spelled out.
	e := &Engine{program: path, dir: dir}
	for _, name := range []string{"HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG"} {
		if v, ok := os.LookupEnv(name); ok {
			e.env = append(e.env, name+"="+v)
		}
	}
	host, err := e.run(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return nil, fmt.Errorf("cannot tell which Docker is in use: %w", err)
	}
	if !strings.HasPrefix(host, "unix://") {
		return nil, errors.New("the docker settings point at another machine; app drills only run on the local engine (check DOCKER_HOST and docker context)")
	}
	e.Host = host
	e.env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "DOCKER_CONFIG=" + dir, "DOCKER_HOST=" + host}

	var server struct {
		Version    string
		Components []struct{ Name string }
	}
	if err := e.runJSON(ctx, &server, "version", "--format", "{{json .Server}}"); err != nil {
		return nil, fmt.Errorf("cannot talk to Docker: %w", err)
	}
	for _, c := range server.Components {
		if strings.Contains(strings.ToLower(c.Name), "podman") {
			return nil, errors.New("this is Podman; app drills need Docker Engine")
		}
	}
	major, _, _ := strings.Cut(server.Version, ".")
	if n, err := strconv.Atoi(major); err != nil {
		return nil, fmt.Errorf("cannot read the Docker version %q", truncate(server.Version, 40))
	} else if n < minMajor {
		return nil, fmt.Errorf("version %s of Docker Engine is too old; app drills need %d or newer, which can seal off a network", server.Version, minMajor)
	}
	e.Version = server.Version

	var info struct {
		OSType          string
		OperatingSystem string
		SecurityOptions []string
		NCPU            int
		DockerRootDir   string
	}
	if err := e.runJSON(ctx, &info, "info", "--format", "{{json .}}"); err != nil {
		return nil, fmt.Errorf("cannot read Docker's settings: %w", err)
	}
	switch {
	case info.OSType != "linux":
		return nil, errors.New("this Docker is set to run Windows containers; app drills need Linux containers")
	case strings.Contains(info.OperatingSystem, "Docker Desktop"):
		return nil, errors.New("this is Docker Desktop; app drills need Docker Engine on Linux")
	case strings.Contains(strings.Join(info.SecurityOptions, " "), "rootless"):
		return nil, errors.New("this Docker runs rootless, where the drill's isolation is not proven yet")
	}
	e.cpus, e.DataDir = info.NCPU, info.DockerRootDir
	return e, nil
}

// maxCPUs is the most processors one container of a drill may use.
const maxCPUs = 2

// cpuLimit is what to give a container. Docker refuses one that may use more
// processors than there are, so a small server gets a smaller limit.
func (e *Engine) cpuLimit() string { return strconv.Itoa(max(1, min(maxCPUs, e.cpus))) }

// run runs docker and returns what it printed, trimmed.
func (e *Engine) run(ctx context.Context, args ...string) (string, error) {
	return e.runInput(ctx, nil, args...)
}

// runInput is run with something for docker to read.
func (e *Engine) runInput(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, e.program, args...) // #nosec G204 -- the user's docker, with arguments built here.
	cmd.Env = e.env
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("docker %s stopped: %w", args[0], ctx.Err())
	}
	if err != nil {
		msg := lastLine(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("docker %s: %s", args[0], truncate(msg, 300))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (e *Engine) runJSON(ctx context.Context, v any, args ...string) error {
	out, err := e.run(ctx, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("docker %s: unexpected answer", args[0])
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return strings.TrimSpace(s[strings.LastIndex(s, "\n")+1:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
