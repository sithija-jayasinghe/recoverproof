package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// lockedDown is how a container that needs nothing from the system runs.
var lockedDown = []string{
	"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
	"--user", "65534:65534", "--pids-limit", "64", "--memory", "128m",
}

type probeOutput struct {
	Addresses []string
	Results   []struct {
		Target  string
		Reached bool
		Detail  string
	}
}

// TestIsolatedNetworkIsClosed proves what app drills will rely on: a
// container on an internal network in "isolated" gateway mode can talk to
// its neighbours and to nothing else. Every escape is also tried from an
// ordinary network, where it must work, because a probe that cannot reach
// anything anywhere would prove nothing.
func TestIsolatedNetworkIsClosed(t *testing.T) {
	requireDocker(t)
	id := randomID(t)
	image := buildProbeImage(t, id)

	open := createNetwork(t, id+"-open")
	other := createNetwork(t, id+"-other")
	internal := createNetwork(t, id+"-internal", "--internal")
	project := newProject(t, time.Now().Add(time.Hour))
	drill := project.ID

	// A service on the host that listens on every address, like many do.
	hostPort := listenOnHost(t)
	// Another project's container on the same Docker.
	serve(t, id+"-neighbour", image, other, "neighbour")
	neighbour := docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+other+"\").IPAddress}}", id+"-neighbour")

	const (
		internetTCP = "tcp:1.1.1.1:443"
		internetDNS = "udpdns:1.1.1.1"
		outsideName = "name:example.com"
		metadata    = "tcp:169.254.169.254:80"
	)
	var host []string
	for _, ip := range hostAddresses(t) {
		host = append(host, "tcp:"+net.JoinHostPort(ip, hostPort))
	}
	neighbourTarget := "tcp:" + net.JoinHostPort(neighbour, "8000")

	// Positive controls: each escape works where it should.
	mustReach := append([]string{internetTCP, internetDNS, outsideName}, host...)
	assertReached(t, "open network", probe(t, image, open, append(mustReach, metadata)...), mustReach)
	assertReached(t, "the other project's network", probe(t, image, other, neighbourTarget), []string{neighbourTarget})

	// Why "internal" alone is not enough: the host is still at the gateway.
	gateway := docker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", internal)
	atGateway := "tcp:" + net.JoinHostPort(gateway, hostPort)
	assertReached(t, "plain internal network", probe(t, image, internal, atGateway), []string{atGateway})

	// The drill network.
	web := startServer(t, project, image)
	escapes := append([]string{internetTCP, internetDNS, outsideName, metadata, neighbourTarget}, host...)
	const smoke = "http://web:8000/health"
	out := probe(t, image, drill, append(escapes, smoke)...)
	for _, r := range out.Results {
		switch {
		case r.Target == smoke:
			if !r.Reached || r.Detail != "200 hello from probe" {
				t.Errorf("drill network: the probe cannot reach the app: %s", r.Detail)
			}
		case r.Reached:
			t.Errorf("drill network: %s was REACHED: %s", r.Target, r.Detail)
		}
	}
	// The host has no address on the drill network, unlike on the plain
	// internal one, so there is nothing at the gateway to connect to.
	if hostOn(t, internal) == "" {
		t.Error("control failed: the host should have an address on the plain internal network")
	}
	if ip := hostOn(t, drill); ip != "" {
		t.Errorf("drill network: the host is on it, at %s", ip)
	}
	// The container has loopback and its one address, so no IPv6 way out.
	for _, a := range out.Addresses {
		if ip, _, err := net.ParseCIDR(a); err != nil || !ip.IsLoopback() && !subnet(t, drill).Contains(ip) {
			t.Errorf("drill network: unexpected address %s", a)
		}
	}

	// The host cannot reach the app either, so a drill has to send its
	// requests from a container on the same network.
	ip := docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+drill+"\").IPAddress}}", web)
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, "8000"), 3*time.Second); err == nil {
		_ = c.Close()
		t.Errorf("the host reached the app at %s", ip)
	} else {
		t.Logf("host to app: %v", err)
	}
}

// newProject makes a drill project with its network, on the real engine.
func newProject(t *testing.T, deadline time.Time) *Project {
	t.Helper()
	ctx := context.Background()
	e, err := Find(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.NewProject(t.TempDir(), deadline)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Remove(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := p.CreateNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	return p
}

// startServer runs the probe's web server in the drill, as "web".
func startServer(t *testing.T, p *Project, image string) string {
	t.Helper()
	ctx := context.Background()
	name, err := p.Create(ctx, Container{Name: "web", Image: image, Command: []string{"/probe", "serve", ":8000"}, Locked: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	return name
}

// requireDocker skips where the test cannot run. CI sets
// RECOVERPROOF_REQUIRE_DOCKER, which turns the skip into a failure.
func requireDocker(t *testing.T) {
	t.Helper()
	why := ""
	if runtime.GOOS != "linux" {
		why = "app drills are for Linux"
	} else if out, err := exec.Command("docker", "version", "-f", "{{.Server.Version}}").CombinedOutput(); err != nil {
		why = "docker is not usable: " + strings.TrimSpace(string(out)+" "+err.Error())
	} else {
		t.Logf("Docker Engine %s", bytes.TrimSpace(out))
		return
	}
	if os.Getenv("RECOVERPROOF_REQUIRE_DOCKER") != "" {
		t.Fatal(why)
	}
	t.Skip(why)
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func randomID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "recoverproof-test-" + hex.EncodeToString(b)
}

// buildProbeImage imports an image that holds the probe and nothing else,
// so the test pulls nothing from a registry.
func buildProbeImage(t *testing.T, id string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "probe")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "./testdata/probe")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build probe: %v: %s", err, out)
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	if err := w.WriteHeader(&tar.Header{Name: "probe", Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	image := id + ":probe"
	// The image asks for an unnamed volume, as many app images do.
	cmd := exec.Command("docker", "import", "--change", "VOLUME /scratch", "-", image)
	cmd.Stdin = &archive
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker import: %v: %s", err, out)
	}
	t.Cleanup(func() { docker(t, "image", "rm", "-f", image) })
	return image
}

func createNetwork(t *testing.T, name string, flags ...string) string {
	t.Helper()
	docker(t, append(append([]string{"network", "create", "--driver", "bridge"}, flags...), name)...)
	t.Cleanup(func() { docker(t, "network", "rm", name) })
	return name
}

// serve starts a container that answers HTTP on port 8000.
func serve(t *testing.T, name, image, network, alias string) string {
	t.Helper()
	args := append([]string{"run", "-d", "--name", name, "--network", network, "--network-alias", alias}, lockedDown...)
	docker(t, append(args, image, "/probe", "serve", ":8000")...)
	t.Cleanup(func() { docker(t, "rm", "-f", "-v", name) })
	return name
}

// probe tries to reach targets from a new container on network.
func probe(t *testing.T, image, network string, targets ...string) probeOutput {
	t.Helper()
	args := append([]string{"run", "--rm", "--network", network}, lockedDown...)
	raw := docker(t, append(append(args, image, "/probe", "reach"), targets...)...)
	var out probeOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("probe output %q: %v", raw, err)
	}
	if len(out.Results) != len(targets) {
		t.Fatalf("probe returned %d results for %d targets", len(out.Results), len(targets))
	}
	t.Logf("%s, addresses %v", network, out.Addresses)
	for _, r := range out.Results {
		t.Logf("  reached=%-5v %s: %s", r.Reached, r.Target, r.Detail)
	}
	return out
}

func assertReached(t *testing.T, where string, out probeOutput, targets []string) {
	t.Helper()
	reached := map[string]bool{}
	for _, r := range out.Results {
		reached[r.Target] = r.Reached
	}
	for _, target := range targets {
		if !reached[target] {
			t.Errorf("control failed: %s should reach %s, so this test proves nothing about it", where, target)
		}
	}
}

func listenOnHost(t *testing.T) (port string) {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

// hostAddresses lists the host's own IPv4 addresses, Docker's default bridge
// included when it is up.
func hostAddresses(t *testing.T) []string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	if len(out) == 0 {
		t.Fatal("the host has no address to test with")
	}
	return out
}

// subnet returns the network's IPv4 range.
func subnet(t *testing.T, network string) *net.IPNet {
	t.Helper()
	_, n, err := net.ParseCIDR(docker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", network))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// hostOn returns the host's own address on network, or "" when it has none.
func hostOn(t *testing.T, network string) string {
	t.Helper()
	n := subnet(t, network)
	for _, ip := range hostAddresses(t) {
		if n.Contains(net.ParseIP(ip)) {
			return ip
		}
	}
	return ""
}
