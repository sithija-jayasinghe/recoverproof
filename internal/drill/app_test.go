package drill

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/dockertest"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

func appConfig(t *testing.T, backup, compose, env string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"docker-compose.yml": compose, "drill.env": env} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &config.Config{
		Drill: "app", Source: config.Source{Type: "sqlite", Path: backup}, Timeout: config.Duration(2 * time.Minute),
		App: &config.App{
			ComposeFile: filepath.Join(dir, "docker-compose.yml"), EnvFile: filepath.Join(dir, "drill.env"),
			Services: []string{"web"}, Database: "/app/data/notes.db", ReadyWithin: config.Duration(time.Minute),
			Pages: []config.Page{
				{Name: "health", Service: "web", Port: 8000, Path: "/health", Status: 200},
				{Name: "a known note", Service: "web", Port: 8000, Path: "/notes/2", Status: 200, Contains: "s3cr3t second"},
			},
		},
	}
}

// notesDB is a backup of a live app: in WAL mode, as most are.
func notesDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "backup.db")
	makeDB(t, p, "PRAGMA journal_mode=WAL", "CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)",
		"INSERT INTO notes (text) VALUES ('first'), ('s3cr3t second')")
	return p
}

// Where Docker cannot be used, every app check is there as a failure and
// nothing is restored.
func TestAppDrillWithoutDocker(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	}
	r, sandboxes := runDrill(t, appConfig(t, notesDB(t), "services: {web: {image: a}}", ""))
	if r.Passed() {
		t.Fatal("the drill passed without starting the app")
	}
	for _, name := range []string{"precheck.docker", "app.sealed", "app.start", "app.page.health", "app.page.a known note", "app.still_up", "data.integrity"} {
		if c := check(t, r, name); c.Status != report.Fail {
			t.Errorf("%s = %s", name, c.Status)
		}
	}
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, "restore.") {
			t.Errorf("%s ran although Docker is not usable", c.Name)
		}
	}
	if left, _ := os.ReadDir(sandboxes); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestAppDrill(t *testing.T) {
	dockertest.Require(t)
	id := dockertest.ID(t)
	image := dockertest.Image(t, id, "notes", "../appdrill/testdata/notes", "USER 1000:1000", `ENTRYPOINT ["/notes"]`, `CMD ["serve"]`)
	program := filepath.Join(t.TempDir(), "recoverproof")
	build := exec.Command("go", "build", "-trimpath", "-o", program, "../../cmd/recoverproof")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	const good = `services:
  web:
    image: ${IMAGE}
    container_name: notes-web
    ports: ["8000:8000"]
    restart: always
    environment: {DATABASE: /app/data/notes.db, GREETING: "${GREETING}"}
    volumes: ["./data:/app/data"]
    healthcheck: {test: [CMD, /notes, check, "http://127.0.0.1:8000/health"]}
`
	env := "IMAGE=" + image + "\nGREETING=hello\n"

	run := func(t *testing.T, ctx context.Context, c *config.Config) *report.Report {
		t.Helper()
		before := fileHash(t, c.Source.Path)
		sandboxes := t.TempDir()
		r := Run(ctx, c, Options{Version: "test", Trigger: "test", TempDir: sandboxes, Program: program})
		if fileHash(t, c.Source.Path) != before {
			t.Error("the backup changed")
		}
		if left, _ := os.ReadDir(sandboxes); len(left) > 0 {
			t.Errorf("files left behind: %v", left)
		}
		for _, kind := range []string{"container", "network", "volume", "image"} {
			args := []string{kind, "ls", "--quiet", "--filter", "label=io.github.sithija-jayasinghe.recoverproof.drill"}
			if kind == "container" {
				args = append(args, "--all")
			}
			if out := dockertest.Run(t, args...); out != "" {
				t.Errorf("a %s was left behind: %s", kind, out)
			}
		}
		var b strings.Builder
		if err := r.WriteJSON(&b); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "s3cr3t") {
			t.Error("the report shows the text that a page should have")
		}
		return r
	}

	t.Run("passes", func(t *testing.T) {
		r := run(t, context.Background(), appConfig(t, notesDB(t), good, env))
		if !r.Passed() {
			t.Fatalf("errors: %v", r.Errors)
		}
		want := []string{"precheck.docker", "precheck.app", "app.sealed", "app.start", "app.page.health", "app.page.a known note", "app.still_up"}
		for _, name := range want {
			check(t, r, name)
		}
		if r.App == nil || r.App.ReadySeconds == nil || !strings.HasPrefix(r.App.Docker, "docker ") || !strings.HasPrefix(r.App.Images["web"], "sha256:") {
			t.Errorf("unexpected app evidence: %+v", r.App)
		}
		t.Logf("start: %s; whole drill %.1fs", check(t, r, "app.start").Detail, r.DurationS)
	})

	// The files are in the folder of the database. One of the app's other
	// mounts hides a part of it.
	withFiles := strings.NewReplacer("GREETING:", "FILES: /app/data/uploads, GREETING:", `volumes: ["./data:/app/data"]`, `volumes: ["./data:/app/data", "cache:/app/data/cache"]`).
		Replace(good) + "volumes: {cache: }\n"
	filesApp := func(t *testing.T) *config.Config {
		c := appConfig(t, notesDB(t), withFiles, env)
		makeDB(t, c.Source.Path, "PRAGMA journal_mode=DELETE", "CREATE TABLE uploads (path TEXT, size INTEGER)", "INSERT INTO uploads VALUES ('uploads/s3cr3t-bill', 2)")
		c.App.StartEmpty = []string{"web:/app/data/cache"}
		c.App.Pages = append(c.App.Pages, config.Page{Name: "a file", Service: "web", Port: 8000, Path: "/files/s3cr3t-bill", Status: 200, Contains: "file: 42"})
		c.Files = []config.Files{{
			Name: "uploads", RestoreTo: "web:/app/data", MinFiles: 1, MaxSize: 1 << 20, MaxFiles: 100, ListedBy: "SELECT path, size FROM uploads",
			Path: folder(t, map[string]string{"uploads/s3cr3t-bill": "42", "notes.db": "an old copy", "notes.db-wal": "x", "cache/old": "x"}),
		}}
		return c
	}
	t.Run("passes with files", func(t *testing.T) {
		c := filesApp(t)
		before := state(t, c.Files[0].Path)
		r := run(t, context.Background(), c)
		if !r.Passed() {
			t.Fatalf("errors: %v", r.Errors)
		}
		if state(t, c.Files[0].Path) != before {
			t.Error("the files backup changed")
		}
		f := r.Files[0]
		if f.RestoredTo != "web:/app/data" || *f.FileCount != 4 || *f.LeftOutDatabase != 2 || *f.LeftOutHidden != 1 {
			t.Errorf("unexpected evidence: %+v", f)
		}
		if got := check(t, r, "files.uploads.min_files").Detail; got != "1 file(s)" {
			t.Errorf("only what the app gets counts: %s", got)
		}
	})
	for _, tt := range []struct {
		name, fails, want string
		notRun            []string
		change            func(*testing.T, *config.Config)
	}{
		{"lost file", "files.uploads.listed", "1 missing", nil, func(t *testing.T, c *config.Config) {
			c.Files[0].Path = folder(t, map[string]string{"uploads/another": "42"})
		}},
		{"lost file, page only", "app.page.a file", "got status 404", nil, func(t *testing.T, c *config.Config) {
			c.Files[0].Path, c.Files[0].ListedBy = folder(t, map[string]string{"uploads/another": "42"}), ""
		}},
		{"listed file is hidden", "files.uploads.listed", "1 missing", nil, func(_ *testing.T, c *config.Config) {
			c.Files[0].ListedBy = "SELECT 'cache/old'"
		}},
		{"live folder", "precheck.files.uploads", "the live app uses", []string{"files.uploads.listed", "app.start", "data.integrity"}, func(t *testing.T, c *config.Config) {
			c.Files[0].Path = filepath.Join(filepath.Dir(c.App.ComposeFile), "data")
			if err := os.Mkdir(c.Files[0].Path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"nowhere to put them", "precheck.app", "would lose the files", []string{"files.uploads.listed", "app.start"}, func(_ *testing.T, c *config.Config) {
			c.Files[0].RestoreTo = "web:/app/other"
		}},
		{"files cannot be read", "restore.files.uploads", "holds no files", []string{"files.uploads.listed", "app.sealed", "app.start"}, func(t *testing.T, c *config.Config) {
			c.Files[0].Path = t.TempDir()
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := filesApp(t)
			tt.change(t, c)
			r := run(t, context.Background(), c)
			if got := check(t, r, tt.fails); r.Passed() || got.Status != report.Fail || !strings.Contains(got.Detail, tt.want) {
				t.Errorf("%s = %s %q, want a failure with %q", tt.fails, got.Status, got.Detail, tt.want)
			}
			for _, name := range tt.notRun {
				if got := check(t, r, name); got.Status != report.Fail || !strings.HasPrefix(got.Detail, "not run") {
					t.Errorf("%s = %s %q, want not run", name, got.Status, got.Detail)
				}
			}
		})
	}

	for _, tt := range []struct {
		name, fails, want string
		notRun            []string
		change            func(*config.Config)
		compose           string
	}{
		{"known note is gone", "app.page.a known note", "got status 404", nil, func(c *config.Config) {
			makeDB(t, c.Source.Path, "PRAGMA journal_mode=DELETE", "DELETE FROM notes WHERE id = 2")
		}, good},
		{"app cannot use the data", "app.start", "service web stopped", []string{"app.page.health", "app.still_up"}, func(c *config.Config) {
			c.App.Database = "/app/data/other.db"
		}, good},
		{"risky Compose file", "precheck.app", "full control of this machine", []string{"app.sealed", "app.start", "data.integrity"}, nil, strings.Replace(good, "restart: always", "privileged: true", 1)},
		{"variable missing", "precheck.app", "variable GREETING", []string{"app.start"}, func(c *config.Config) {
			c.App.EnvFile = ""
		}, strings.Replace(good, "${IMAGE}", "notes:1", 1)},
		{"image missing", "precheck.app", "not on this machine", []string{"app.start"}, nil, strings.Replace(good, "${IMAGE}", "recoverproof.invalid/nope:1", 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := appConfig(t, notesDB(t), tt.compose, env)
			if tt.change != nil {
				tt.change(c)
			}
			r := run(t, context.Background(), c)
			if r.Passed() {
				t.Fatal("the drill passed")
			}
			if got := check(t, r, tt.fails); got.Status != report.Fail || !strings.Contains(got.Detail, tt.want) {
				t.Errorf("%s = %s %q, want a failure with %q", tt.fails, got.Status, got.Detail, tt.want)
			}
			for _, name := range tt.notRun {
				if got := check(t, r, name); got.Status != report.Fail || !strings.HasPrefix(got.Detail, "not run") {
					t.Errorf("%s = %s %q, want not run", name, got.Status, got.Detail)
				}
			}
		})
	}

	t.Run("keeps logs only when asked", func(t *testing.T) {
		c := appConfig(t, notesDB(t), good, env)
		c.App.Database = "/app/data/other.db" // The app will not find its data.
		c.App.Logs = filepath.Join(t.TempDir(), "app.log")
		if err := os.WriteFile(c.App.Logs, []byte("old"), 0o666); err != nil {
			t.Fatal(err)
		}
		r := run(t, context.Background(), c)
		b, err := os.ReadFile(c.App.Logs)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(b); !strings.HasPrefix(s, "== web\n") || !strings.Contains(s, "unable to open database file") {
			t.Errorf("the log does not say what went wrong: %q", s)
		}
		if fi, _ := os.Stat(c.App.Logs); fi.Mode().Perm() != 0o600 {
			t.Errorf("the log has mode %v", fi.Mode())
		}
		if strings.Contains(strings.Join(r.Errors, " "), "unable to open") {
			t.Error("the app's log got into the report")
		}
		c.App.Logs = filepath.Join(t.TempDir(), "missing", "app.log")
		if got := check(t, run(t, context.Background(), c), "app.logs"); got.Status != report.Fail {
			t.Errorf("app.logs = %s", got.Status)
		}
	})

	t.Run("interrupted", func(t *testing.T) {
		c := appConfig(t, notesDB(t), strings.Replace(good, "http://127.0.0.1:8000/health", "http://127.0.0.1:1/", 1), env)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(6*time.Second, cancel)
		if r := run(t, ctx, c); r.Passed() || check(t, r, "app.start").Status != report.Fail {
			t.Errorf("an interrupted drill must fail at app.start: %v", names(r))
		}
	})
}
