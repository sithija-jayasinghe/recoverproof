package appdrill

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"

	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/dockertest"
)

// restored makes a database like the one a drill has just checked.
func restored(t *testing.T) Database {
	t.Helper()
	p := filepath.Join(t.TempDir(), "restored.db")
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(p))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)", "INSERT INTO notes (text) VALUES ('first'), ('second')"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return Database{Path: p, SHA256: hashOf(t, p)}
}

func hashOf(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type world struct {
	engine       *docker.Engine
	notes, probe string
}

func newWorld(t *testing.T) world {
	t.Helper()
	dockertest.Require(t)
	e, err := docker.Find(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := dockertest.ID(t)
	return world{
		engine: e,
		// Run as an ordinary user, the way a careful image does.
		notes: dockertest.Image(t, id, "notes", "./testdata/notes", "USER 1000:1000", `ENTRYPOINT ["/notes"]`, `CMD ["serve"]`),
		probe: dockertest.Image(t, id, "probe", "../docker/testdata/probe"),
	}
}

func (w world) load(t *testing.T, file string, services ...string) *compose.App {
	t.Helper()
	name := filepath.Join(t.TempDir(), "docker-compose.yml")
	if err := os.WriteFile(name, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := compose.Load(context.Background(), w.engine, name, compose.Options{
		Services: services, Database: "/app/data/db/notes.db",
		Env: map[string]string{"IMAGE": w.notes, "GREETING": "hi from the drill"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// loadWith is load with the user's start_empty list.
func (w world) loadWith(t *testing.T, file string, startEmpty []string, services ...string) *compose.App {
	t.Helper()
	name := filepath.Join(t.TempDir(), "docker-compose.yml")
	if err := os.WriteFile(name, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := compose.Load(context.Background(), w.engine, name, compose.Options{
		Services: services, Database: "/app/data/db/notes.db", StartEmpty: startEmpty,
		Env: map[string]string{"IMAGE": w.notes},
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func (w world) project(t *testing.T) *docker.Project {
	t.Helper()
	ctx := context.Background()
	p, err := w.engine.NewProject(t.TempDir(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Remove(ctx); err != nil {
			t.Error(err)
		}
		if out := dockertest.Run(t, "image", "ls", "-q", "--filter", "reference="+p.ID); out != "" {
			t.Errorf("the drill's own image was left behind: %s", out)
		}
	})
	if err := p.CreateNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodApp = `services:
  web:
    image: ${IMAGE}
    environment: [GREETING, "DATABASE=/app/data/db/notes.db"]
    volumes: ["./live-data:/app/data"]
    healthcheck:
      test: ["CMD", "/notes", "check", "http://127.0.0.1:8000/health"]
    depends_on:
      prepare: {condition: service_completed_successfully}
  prepare:
    image: ${IMAGE}
    command: ["exit", "0"]
  worker:
    image: ${IMAGE}
    entrypoint: ["/notes", "sleep"]
    depends_on:
      web: {condition: service_healthy}
`

func TestStartRunsTheAppOnTheRestoredData(t *testing.T) {
	w := newWorld(t)
	db := restored(t)
	p := w.project(t)
	run, err := Start(context.Background(), w.engine, p, w.load(t, goodApp, "worker", "web", "prepare"), db, nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ready after %s", run.ReadyAfter)
	if run.ReadyAfter <= 0 || len(run.Containers) != 3 || !strings.HasPrefix(run.Images["web"], "sha256:") {
		t.Errorf("unexpected result: %+v", run)
	}

	// Ask the app for a note that only the restored database has.
	out := dockertest.Run(t, "run", "--rm", "--network", p.ID, w.probe, "/probe", "reach", "http://web:8000/notes/2")
	if want := "200 note: second, user 1000, greeting hi from the drill"; !strings.Contains(out, want) {
		t.Errorf("the app answered %s, want %q", out, want)
	}
	// The app wrote to its copy when it started. The checked one is as it was.
	if got := hashOf(t, db.Path); got != db.SHA256 {
		t.Error("the app changed the checked database")
	}
}

// The image runs as an ordinary user and does not have the folder, so nothing
// but the drill can make it writable.
func TestAnOrdinaryUserCanWriteToAnEmptyMount(t *testing.T) {
	w := newWorld(t)
	app := w.loadWith(t, `services:
  web:
    image: ${IMAGE}
    command: [write, /app/cache/file]
    volumes: ["files:/app/data", "./cache:/app/cache"]
volumes: {files: }
`, []string{"web:/app/cache"}, "web")
	p := w.project(t)
	run, err := Start(context.Background(), w.engine, p, app, restored(t), nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := run.StillUp(context.Background(), p); err != nil {
		t.Errorf("the app could not write: %v", err)
	}
}

// With real Docker, an empty folder of the machine hides the files that the
// image has there, and an empty volume gets a copy of them. An app must not
// find more in a drill than it would after a real recovery.
func TestEmptyMountsAreLikeDocker(t *testing.T) {
	w := newWorld(t)
	// The same image, with a file in /seeded.
	id := dockertest.ID(t)
	seeded := filepath.Join(t.TempDir(), "seeded")
	if err := os.Mkdir(seeded, 0o755); err != nil { // #nosec G301 -- the image's user has to read it.
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seeded, "default.conf"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dockertest.Run(t, "create", "--name", id, w.notes)
	t.Cleanup(func() { dockertest.Run(t, "rm", "--force", id) })
	dockertest.Run(t, "cp", seeded, id+":/")
	dockertest.Run(t, "commit", id, id+":seeded")
	t.Cleanup(func() { dockertest.Run(t, "image", "rm", "--force", id+":seeded") })
	w.notes = id + ":seeded"

	app := w.loadWith(t, `services:
  folder:
    image: ${IMAGE}
    command: [count, /seeded, "0"]
    volumes: ["files:/app/data", "./conf:/seeded"]
  volume:
    image: ${IMAGE}
    command: [count, /seeded, "1"]
    volumes: ["conf:/seeded"]
  bare:
    image: ${IMAGE}
    command: [count, /seeded, "0"]
    volumes: [{type: volume, source: bare, target: /seeded, volume: {nocopy: true}}]
volumes: {files: , conf: , bare: }
`, []string{"folder:/seeded", "volume:/seeded", "bare:/seeded"}, "folder", "volume", "bare")
	p := w.project(t)
	run, err := Start(context.Background(), w.engine, p, app, restored(t), nil, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := run.StillUp(context.Background(), p); err != nil {
		t.Errorf("not the files that Docker would show: %v", err)
	}
}

// An empty command or entrypoint must mean what it means to Compose.
func TestEmptyCommandIsLikeCompose(t *testing.T) {
	w := newWorld(t)
	for name, extra := range map[string]string{
		"none":                 "",
		"empty command":        "    command: []\n",
		"empty command, text":  "    command: \"\"\n",
		"empty entrypoint":     "    entrypoint: []\n",
		"entrypoint only":      "    entrypoint: [/notes]\n",
		"both, command empty":  "    entrypoint: [/notes, sleep]\n    command: []\n",
		"entrypoint then args": "    entrypoint: [/notes]\n    command: [sleep]\n",
	} {
		t.Run(name, func(t *testing.T) {
			file := "services:\n  web:\n    image: ${IMAGE}\n" + extra + "    volumes: [\"files:/app/data\"]\nvolumes: {files: }\n"
			dir, project := t.TempDir(), dockertest.ID(t)
			compose := filepath.Join(dir, "docker-compose.yml")
			if err := os.WriteFile(compose, []byte(strings.ReplaceAll(file, "${IMAGE}", w.notes)), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"compose", "--project-name", project, "--file", compose}
			t.Cleanup(func() { dockertest.Run(t, append(args, "down", "--volumes")...) })
			dockertest.Run(t, append(args, "create")...)
			what := func(name string) string {
				return dockertest.Run(t, "container", "inspect", "--format", "{{json .Path}} {{json .Args}}", name)
			}
			want := what(project + "-web-1")

			app, p := w.loadWith(t, file, nil, "web"), w.project(t)
			s := app.Services[0]
			image, err := w.engine.FindImage(context.Background(), s.Image)
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Create(context.Background(), docker.Container{Name: "web", Image: s.Image, Entrypoint: s.Entrypoint, Command: command(s, image)})
			if err != nil {
				t.Fatal(err)
			}
			if got := what(got); got != want {
				t.Errorf("the drill runs %s, compose runs %s", got, want)
			}
		})
	}
}

// Compose allows capitals and dots in a service's name.
func TestServiceNames(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"Web", "web.api", "a-service-with-a-name-of-more-than-forty-characters"} {
		app := w.loadWith(t, "services:\n  "+name+":\n    image: ${IMAGE}\n    environment: {DATABASE: /app/data/db/notes.db}\n    volumes: [\"files:/app/data\"]\n    healthcheck: {test: [CMD, /notes, check, \"http://127.0.0.1:8000/health\"]}\nvolumes: {files: }\n", nil, name)
		p := w.project(t)
		if _, err := Start(context.Background(), w.engine, p, app, restored(t), nil, 20*time.Second); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if out := dockertest.Run(t, "run", "--rm", "--network", p.ID, w.probe, "/probe", "reach", "http://"+name+":8000/notes/2"); !strings.Contains(out, "note: second") {
			t.Errorf("%s: the app answered %s", name, out)
		}
	}
}

func TestStartFailsClearly(t *testing.T) {
	w := newWorld(t)
	// one is an app with one service, which has the given extra lines.
	one := func(extra string) string {
		return "services:\n  web:\n    image: ${IMAGE}\n    volumes: [\"files:/app/data\"]\n    environment: {DATABASE: /app/data/db/notes.db}\n" + extra + "volumes: {files: }\n"
	}
	good := restored(t)
	for _, tt := range []struct {
		name, file, want string
		services         []string
		db               Database
	}{
		{"stops at once", one("    command: [exit, \"3\"]\n"), "service web stopped (exit code 3)", nil, good},
		{"stops without an error", one("    command: [exit, \"0\"]\n"), "service web stopped (exit code 0)", nil, good},
		{"program missing", one("    entrypoint: [/no-such-program]\n"), "service web", nil, good},
		{"never healthy", one("    healthcheck: {test: [CMD, /notes, check, \"http://127.0.0.1:1/\"]}\n"), "not ready within 4s: the health check of service web had not passed", nil, good},
		{"health check needs a shell the image lacks", one("    healthcheck: {test: \"true\"}\n"), "health check of service web had not passed", nil, good},
		{"image missing", strings.Replace(one(""), "${IMAGE}", "recoverproof.invalid/nope:1", 1), "is not on this machine", nil, good},
		{"job fails", one("    depends_on: {job: {condition: service_completed_successfully}}\n") + "", "service job stopped (exit code 5)", []string{"web", "job"}, good},
		{"job never ends", one("    depends_on: {slow: {condition: service_completed_successfully}}\n"), "service slow had not finished", []string{"web", "slow"}, good},
		{"nothing to be healthy", one("    depends_on: {slow: {condition: service_healthy}}\n"), "slow has no health check", []string{"web", "slow"}, good},
		{"database changed after the check", one(""), "changed after it was checked", nil, Database{good.Path, strings.Repeat("0", 64)}},
		{"database gone", one(""), "cannot read the restored database", nil, Database{good.Path + ".gone", good.SHA256}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			file := strings.Replace(tt.file, "volumes: {files: }", "  job:\n    image: ${IMAGE}\n    command: [exit, \"5\"]\n  slow:\n    image: ${IMAGE}\n    command: [sleep]\nvolumes: {files: }", 1)
			services := tt.services
			if services == nil {
				services = []string{"web"}
			}
			_, err := Start(context.Background(), w.engine, w.project(t), w.load(t, file, services...), tt.db, nil, 4*time.Second)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
		})
	}
}

func TestStartStopsWhenInterrupted(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	p := w.project(t)
	app := w.load(t, strings.Replace(goodApp, "http://127.0.0.1:8000/health", "http://127.0.0.1:1/", 1), "web", "prepare")
	time.AfterFunc(3*time.Second, cancel)
	began := time.Now()
	if _, err := Start(ctx, w.engine, p, app, restored(t), nil, time.Minute); err == nil || strings.Contains(err.Error(), "not ready within") {
		t.Errorf("got %v, want the interruption", err)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("stopping took %s", took)
	}
}

func TestHealthTest(t *testing.T) {
	image := []string{"CMD-SHELL", "image check"}
	for _, tt := range []struct {
		name  string
		file  *compose.Health
		image []string
		want  []string
	}{
		{"none", nil, nil, nil},
		{"from the image", nil, image, []string{"/bin/sh", "-c", "image check"}},
		{"only timing in the file", &compose.Health{Retries: 3}, image, []string{"/bin/sh", "-c", "image check"}},
		{"file wins", &compose.Health{Test: []string{"CMD", "a", "b"}}, image, []string{"a", "b"}},
		{"switched off in the file", &compose.Health{Disabled: true}, image, nil},
		{"switched off in the image", nil, []string{"NONE"}, nil},
	} {
		if got := healthTest(tt.file, tt.image); !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}
