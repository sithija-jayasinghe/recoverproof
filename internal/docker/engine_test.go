package docker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeDocker writes a script that answers like docker. It logs the
// environment of every call but the first, which reads the user's settings.
func fakeDocker(t *testing.T, host, server, info string) (program, envLog string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker is a shell script")
	}
	dir := t.TempDir()
	program, envLog = filepath.Join(dir, "docker"), filepath.Join(dir, "env")
	script := `#!/bin/sh
case "$1" in
context) echo '` + host + `'; exit 0;;
version) env >> '` + envLog + `'; echo '` + server + `';;
info) env >> '` + envLog + `'; echo '` + info + `';;
*) echo "unexpected: $*" >&2; exit 1;;
esac
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, envLog
}

const (
	localHost  = "unix:///var/run/docker.sock"
	goodServer = `{"Version":"29.4.2","Components":[{"Name":"Engine"}]}`
	goodInfo   = `{"OSType":"linux","OperatingSystem":"Ubuntu 24.04","SecurityOptions":["name=seccomp,profile=builtin"]}`
)

func TestFindRefusesUnprovenEngines(t *testing.T) {
	for _, tt := range []struct{ name, host, server, info, goos, want string }{
		{"macOS", localHost, goodServer, goodInfo, "darwin", "on Linux"},
		{"remote over ssh", "ssh://me@prod", goodServer, goodInfo, "linux", "another machine"},
		{"remote over tcp", "tcp://10.0.0.5:2376", goodServer, goodInfo, "linux", "another machine"},
		{"no address", "", goodServer, goodInfo, "linux", "another machine"},
		{"too old", localHost, `{"Version":"27.5.1"}`, goodInfo, "linux", "too old"},
		{"unreadable version", localHost, `{"Version":"dev"}`, goodInfo, "linux", "cannot read the Docker version"},
		{"no server", localHost, `null`, goodInfo, "linux", "cannot read the Docker version"},
		{"not JSON", localHost, `oops`, goodInfo, "linux", "unexpected answer"},
		{"Podman", localHost, `{"Version":"28.0.0","Components":[{"Name":"Podman Engine"}]}`, goodInfo, "linux", "Podman"},
		{"rootless", localHost, goodServer, `{"OSType":"linux","SecurityOptions":["name=rootless"]}`, "linux", "rootless"},
		{"Docker Desktop", localHost, goodServer, `{"OSType":"linux","OperatingSystem":"Docker Desktop"}`, "linux", "Docker Desktop"},
		{"Windows containers", localHost, goodServer, `{"OSType":"windows"}`, "linux", "Windows containers"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			program, _ := fakeDocker(t, tt.host, tt.server, tt.info)
			_, err := find(context.Background(), t.TempDir(), program, tt.goos)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "me@prod") {
				t.Error("the error shows the remote address")
			}
		})
	}
	if _, err := find(context.Background(), t.TempDir(), filepath.Join(t.TempDir(), "docker"), "linux"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("missing program: got %v", err)
	}
}

func TestFindDoesNotPassTheEnvironmentOn(t *testing.T) {
	program, envLog := fakeDocker(t, localHost, goodServer, goodInfo)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s3cr3t")
	t.Setenv("HTTP_PROXY", "http://proxy.example")
	t.Setenv("DOCKER_CONTEXT", "someone-elses")
	dir := t.TempDir()
	e, err := find(context.Background(), dir, program, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if want := "docker 29.4.2 (" + localHost + ")"; e.String() != want {
		t.Errorf("String() = %q, want %q", e, want)
	}
	b, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"s3cr3t", "proxy.example", "someone-elses"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("docker was given %s", leak)
		}
	}
	for _, want := range []string{"DOCKER_HOST=" + localHost, "DOCKER_CONFIG=" + dir} {
		if !strings.Contains(string(b), want) {
			t.Errorf("docker was not given %s", want)
		}
	}
}

func TestFindKnowsWhereDockerKeepsItsData(t *testing.T) {
	program, _ := fakeDocker(t, localHost, goodServer, `{"OSType":"linux","NCPU":2,"DockerRootDir":"/mnt/docker"}`)
	e, err := find(context.Background(), t.TempDir(), program, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if e.DataDir != "/mnt/docker" {
		t.Errorf("got %q", e.DataDir)
	}
}

// Docker refuses "--cpus 2" on a server with one processor, and with it every
// app drill there.
func TestCPULimitFitsTheMachine(t *testing.T) {
	for ncpu, want := range map[string]string{"1": "1", "2": "2", "64": "2", "0": "1"} {
		program, _ := fakeDocker(t, localHost, goodServer, `{"OSType":"linux","NCPU":`+ncpu+`}`)
		e, err := find(context.Background(), t.TempDir(), program, "linux")
		if err != nil {
			t.Fatal(err)
		}
		// The rest needs a docker that shows how it was called.
		args := filepath.Join(t.TempDir(), "args")
		script := "#!/bin/sh\n[ \"$1\" = create ] && echo \"$*\" > '" + args + "'\nexit 1\n"
		e.program = filepath.Join(t.TempDir(), "docker")
		if err := os.WriteFile(e.program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		p := &Project{ID: "recoverproof-drill-x", dir: t.TempDir(), network: "recoverproof-drill-x", engine: e}
		_, _ = p.Create(context.Background(), Container{Name: "web", Image: "app:1"})
		got, err := os.ReadFile(args)
		if err != nil || !strings.Contains(string(got), " --cpus "+want+" ") {
			t.Errorf("%s processors: docker got %q (%v), want --cpus %s", ncpu, got, err, want)
		}
	}
}
