package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/dockertest"
)

// TestLiveAppIsUntouched runs a drill next to a live copy of the same app on
// the same Docker, and checks that the live one does not notice.
func TestLiveAppIsUntouched(t *testing.T) {
	dockertest.Require(t)
	ctx := context.Background()
	id := dockertest.ID(t)
	image := buildProbeImage(t, id)

	// The live app, started the way people start theirs.
	dir := t.TempDir()
	file := filepath.Join(dir, "docker-compose.yml")
	compose := fmt.Sprintf(`name: %[1]s-live
services:
  web:
    image: %[2]s
    container_name: %[1]s-live-web
    command: ["/probe", "serve", ":8000"]
    volumes: ["data:/data"]
volumes:
  data:
`, id, image)
	if err := os.WriteFile(file, []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dockertest.Run(t, "compose", "-f", file, "down", "--volumes", "--timeout", "1") })
	dockertest.Run(t, "compose", "-f", file, "up", "--detach")
	live := id + "-live-web"
	marker := filepath.Join(dir, "marker")
	if err := os.WriteFile(marker, []byte("live data"), 0o600); err != nil {
		t.Fatal(err)
	}
	dockertest.Run(t, "cp", marker, live+":/data/marker")

	snapshot := func() string {
		t.Helper()
		back := filepath.Join(t.TempDir(), "marker")
		dockertest.Run(t, "cp", live+":/data/marker", back)
		data, err := os.ReadFile(back)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join([]string{
			inspectSorted(t, live),
			dockertest.Run(t, "network", "inspect", id+"-live_default"),
			dockertest.Run(t, "volume", "inspect", id+"-live_data"),
			string(data),
		}, "\n")
	}
	before := snapshot()

	// The same app in a drill, already expired so that Sweep has work to do.
	p := newProject(t, time.Now().Add(-24*time.Hour))
	volume, err := p.CreateVolume(ctx, "data")
	if err != nil {
		t.Fatal(err)
	}
	name, err := p.Create(ctx, Container{
		Name: "web", Image: image, Command: []string{"/probe", "serve", ":8000"},
		Mounts: []Mount{{Volume: volume, Target: "/data"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	dockertest.Run(t, "cp", marker, name+":/data/marker")
	if err := p.engine.Sweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if left := leftovers(t, p); left != "" {
		t.Errorf("the expired drill is still there: %s", left)
	}
	if err := p.Remove(ctx); err != nil {
		t.Errorf("removing a drill that is already gone: %v", err)
	}

	if after := snapshot(); after != before {
		t.Errorf("the live app changed.\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// inspectSorted is docker container inspect with the mounts in a fixed
// order. Docker lists them in a different order each time.
func inspectSorted(t *testing.T, name string) string {
	t.Helper()
	var all []map[string]any
	if err := json.Unmarshal([]byte(dockertest.Run(t, "container", "inspect", name)), &all); err != nil {
		t.Fatal(err)
	}
	mounts, ok := all[0]["Mounts"].([]any)
	if !ok || len(mounts) == 0 {
		t.Fatal("the container should have mounts")
	}
	sort.Slice(mounts, func(i, j int) bool { return fmt.Sprint(mounts[i]) < fmt.Sprint(mounts[j]) })
	b, err := json.MarshalIndent(all, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSweepLeavesRunningDrills(t *testing.T) {
	dockertest.Require(t)
	ctx := context.Background()
	image := buildProbeImage(t, dockertest.ID(t))
	running := newProject(t, time.Now())
	startServer(t, running, image)
	expired := newProject(t, time.Now().Add(-2*time.Hour))
	startServer(t, expired, image)

	if err := running.engine.Sweep(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if left := leftovers(t, expired); left != "" {
		t.Errorf("the expired drill is still there: %s", left)
	}
	if n := dockertest.Run(t, "inspect", "-f", "{{.State.Running}}", running.ID+"-web"); n != "true" {
		t.Errorf("the running drill was stopped (running=%s)", n)
	}
}

func TestRemoveLeavesNothing(t *testing.T) {
	dockertest.Require(t)
	ctx := context.Background()
	image := buildProbeImage(t, dockertest.ID(t))
	p := newProject(t, time.Now().Add(time.Hour))
	if _, err := p.CreateVolume(ctx, "data"); err != nil {
		t.Fatal(err)
	}
	name := startServer(t, p, image)
	// The volume that the image asked for has no label of ours.
	unnamed := dockertest.Run(t, "inspect", "-f", "{{range .Mounts}}{{.Name}}{{end}}", name)
	if unnamed == "" {
		t.Fatal("control failed: the image should have made an unnamed volume")
	}
	if left := leftovers(t, p); strings.Count(left, "\n") != 2 {
		t.Fatalf("control failed: want a container, a network and a volume, got:\n%s", left)
	}
	if err := p.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if left := leftovers(t, p); left != "" {
		t.Errorf("left behind: %s", left)
	}
	if out := dockertest.Run(t, "volume", "ls", "-q", "--filter", "name="+unnamed); out != "" {
		t.Errorf("the image's unnamed volume was left behind: %s", out)
	}
}

// What a drill's container gets, as Docker sees it.
func TestContainerSettings(t *testing.T) {
	dockertest.Require(t)
	ctx := context.Background()
	image := buildProbeImage(t, dockertest.ID(t))
	p := newProject(t, time.Now().Add(time.Hour))
	env := map[string]string{"PLAIN": "a b", "HASH": "#1", "EQUALS": "a=b", "QUOTES": `"x"`, "EMPTY": ""}
	name, err := p.Create(ctx, Container{Name: "web", Image: image, Command: []string{"/probe", "serve", ":8000"}, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	var got []struct {
		Config     struct{ Env []string }
		State      struct{ Running bool }
		HostConfig struct {
			LogConfig                    struct{ Type string }
			SecurityOpt, CapDrop, CapAdd []string
			Memory, NanoCpus, PidsLimit  int64
			PortBindings                 map[string]any
			RestartPolicy                struct{ Name string }
		}
	}
	if err := json.Unmarshal([]byte(dockertest.Run(t, "container", "inspect", name)), &got); err != nil {
		t.Fatal(err)
	}
	c := got[0]
	if c.State.Running {
		t.Error("Create must not start the container")
	}
	for k, v := range env {
		if !strings.Contains("\n"+strings.Join(c.Config.Env, "\n")+"\n", "\n"+k+"="+v+"\n") {
			t.Errorf("variable %s did not arrive as %q: %v", k, v, c.Config.Env)
		}
	}
	h := c.HostConfig
	if h.LogConfig.Type != "json-file" || h.Memory == 0 || h.NanoCpus == 0 || h.PidsLimit <= 0 || len(h.CapAdd) > 0 ||
		len(h.PortBindings) > 0 || h.RestartPolicy.Name != "no" || !strings.Contains(strings.Join(h.SecurityOpt, " "), "no-new-privileges") {
		t.Errorf("unexpected settings: %+v", h)
	}
	if files, _ := os.ReadDir(p.dir); len(files) > 0 {
		t.Errorf("the file with the variables was left behind: %v", files)
	}
	// An image that is not on the machine is refused, not downloaded.
	if _, err := p.Create(ctx, Container{Name: "missing", Image: "recoverproof.invalid/nope:1"}); err == nil {
		t.Error("a missing image must fail")
	}
}

// Docker refuses a container that may use more processors than there are,
// which is why the limit has to fit the machine.
func TestDockerRefusesTooManyCPUs(t *testing.T) {
	dockertest.Require(t)
	image := buildProbeImage(t, dockertest.ID(t))
	out, err := exec.Command("docker", "create", "--cpus", strconv.Itoa(runtime.NumCPU()+1), image).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "CPUs available") {
		t.Errorf("got %v: %s", err, out)
	}
}

func TestCreateRefusesUnsafeInput(t *testing.T) {
	p := &Project{ID: "recoverproof-drill-x", dir: t.TempDir(), network: "recoverproof-drill-x", engine: &Engine{program: "/nonexistent"}}
	ok := Container{Name: "web", Image: "app:1"}
	for name, change := range map[string]func(*Container){
		"name with a slash":      func(c *Container) { c.Name = "../web" },
		"option as a name":       func(c *Container) { c.Name = "--privileged" },
		"name too long to find":  func(c *Container) { c.Name = strings.Repeat("a", 64) },
		"option as an image":     func(c *Container) { c.Image = "--privileged" },
		"no image":               func(c *Container) { c.Image = "" },
		"somebody else's volume": func(c *Container) { c.Mounts = []Mount{{Volume: "prod-data", Target: "/data"}} },
		"host directory":         func(c *Container) { c.Mounts = []Mount{{Volume: "/var/lib/app", Target: "/data"}} },
		"option in a path":       func(c *Container) { c.Mounts = []Mount{{Volume: p.ID + "-db", Target: "/data,volume-driver=x"}} },
		"option as an alias":     func(c *Container) { c.Aliases = []string{"--privileged"} },
		"line break in a value":  func(c *Container) { c.Env = map[string]string{"A": "1\nB=2"} },
		"bad variable name":      func(c *Container) { c.Env = map[string]string{"A=B": "1"} },
	} {
		c := ok
		change(&c)
		if _, err := p.Create(context.Background(), c); err == nil || strings.Contains(err.Error(), "nonexistent") {
			t.Errorf("%s: got %v, want a refusal before docker runs", name, err)
		}
	}
	if err := p.Start(context.Background(), "live-web"); err == nil || strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("starting another project's container: got %v", err)
	}
}

// leftovers lists what still carries the project's label, one per line.
func leftovers(t *testing.T, p *Project) string {
	t.Helper()
	var out []string
	for _, args := range [][]string{
		{"ps", "-a", "--format", "container {{.Names}}"},
		{"network", "ls", "--format", "network {{.Name}}"},
		{"volume", "ls", "--format", "volume {{.Name}}"},
	} {
		b, err := exec.Command("docker", append(args, "--filter", "label="+drillLabel+"="+p.ID)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		if s := strings.TrimSpace(string(b)); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}
