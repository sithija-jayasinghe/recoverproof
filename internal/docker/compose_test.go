package docker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Compose is told where the app is, so that it can say which folders are the
// live app's, and nothing else about the user.
func TestComposeConfigKnowsTheAppsFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker is a shell script")
	}
	dir, private := t.TempDir(), t.TempDir()
	log := filepath.Join(dir, "log")
	program := filepath.Join(dir, "docker")
	script := "#!/bin/sh\n[ \"$2\" = version ] && exit 0\nfor a in \"$@\"; do echo \"arg $a\"; done > '" + log + "'\nenv >> '" + log + "'\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", "/home/somebody")
	t.Setenv("COMPOSE_FILE", "/nope")
	e := &Engine{program: program, dir: private, env: []string{"HOME=" + private, "DOCKER_CONFIG=" + private}}
	if _, err := e.ComposeConfig(context.Background(), "/srv/app", []byte("services: {}"), map[string]string{"TAG": "1"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(b), "\n")
	for _, want := range []string{"arg /srv/app", "HOME=/home/somebody", "DOCKER_CONFIG=" + private, "TAG=1"} {
		if !slices.Contains(got, want) {
			t.Errorf("docker compose was not given %s", want)
		}
	}
	for _, line := range got {
		if strings.HasPrefix(line, "COMPOSE_FILE=") || strings.HasPrefix(line, "arg /srv/app/") {
			t.Errorf("docker compose was given %s", line)
		}
	}
	if i := slices.Index(got, "arg --file"); i < 0 || !strings.HasPrefix(got[i+1], "arg "+private) {
		t.Error("docker compose must read the drill's own copy of the file")
	}
}
