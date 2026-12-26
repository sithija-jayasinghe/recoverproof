package compose

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
)

var shopOptions = Options{
	Services: []string{"web", "worker", "redis"}, Env: shopEnv,
	Database: "/app/data/shop.db", StartEmpty: []string{"redis:/data", "web:/app/uploads"},
}

func wantShop() *App {
	appEnv := map[string]string{
		"DATABASE": "/app/data/shop.db", "REDIS_URL": "redis://shop-redis:6379/0", "SECRET_KEY": "made-up",
		"MODE": "production", "PRICE": "$5", "WORKERS": "2", "DEBUG": "no",
		// From the drill's variables, in place of prod.env.
		"TAG": "1.4", "SMTP_HOST": "nowhere",
	}
	return &App{
		DatabaseVolume: "data0", DatabasePath: "shop.db", EmptyVolumes: []string{"data1", "data2"}, Live: []string{"/tmp/x/data"},
		Services: []Service{
			{
				Name: "redis", Image: "redis:7", Aliases: []string{"shop-redis"}, Env: map[string]string{},
				Mounts: []Mount{{"data2", "/data", false, false}},
				Health: &Health{Test: []string{"CMD-SHELL", "redis-cli ping"}, Interval: 5 * time.Second},
			},
			{
				Name: "web", Image: "shop/app:1.4", Aliases: []string{"shop-web"}, Env: appEnv,
				Command:   []string{"gunicorn", "--bind", "0.0.0.0:8000", "shop:make_app()"},
				Tmpfs:     []string{"/tmp"},
				Mounts:    []Mount{{"data0", "/app/data", false, true}, {"data1", "/app/uploads", true, false}},
				DependsOn: []Dependency{{"redis", "service_healthy"}},
				Health: &Health{
					Test:     []string{"CMD", "curl", "-f", "http://localhost:8000/health"},
					Interval: 90 * time.Second, Timeout: 5 * time.Second, StartPeriod: 10 * time.Second, Retries: 3,
				},
			},
			{
				Name: "worker", Image: "shop/app:1.4", Entrypoint: []string{"python", "-m"}, Command: []string{"shop.worker"},
				Env:  map[string]string{"SECRET_KEY": "made-up", "DATABASE": "/data/shop.db", "SMTP": "nowhere:25"},
				User: "1000:1000", WorkDir: "/app", Init: true, ReadOnly: true,
				// The same data as web has, at the path this service uses.
				Mounts:    []Mount{{"data0", "/data", false, true}},
				DependsOn: []Dependency{{"redis", "service_started"}},
			},
		},
	}
}

func assertApp(t *testing.T, got, want *App) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	a, _ := json.MarshalIndent(got, "", " ")
	b, _ := json.MarshalIndent(want, "", " ")
	t.Errorf("got:\n%s\nwant:\n%s", a, b)
}

func TestReadShop(t *testing.T) {
	got, err := Read(testdata(t, "shop.json"), []string{"web"}, shopOptions)
	if err != nil {
		t.Fatal(err)
	}
	assertApp(t, got, wantShop())
}

// The real docker compose must lead to the same app as the saved answer.
func TestLoadWithRealCompose(t *testing.T) {
	if runtime.GOOS != "linux" {
		if os.Getenv("RECOVERPROOF_REQUIRE_DOCKER") != "" {
			t.Fatal("app drills are for Linux")
		}
		t.Skip("app drills are for Linux")
	}
	file := testdata(t, "shop.yml")
	// Compose must not see any of these.
	dir := t.TempDir()
	t.Setenv("MODE", "from-the-shell")
	t.Setenv("COMPOSE_PROFILES", "x")
	for name, data := range map[string]string{
		"docker-compose.yml": string(file), ".env": "MODE=from-dot-env\n", "prod.env": "REAL_SECRET=1\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	e, err := docker.Find(context.Background(), t.TempDir())
	if err != nil {
		if os.Getenv("RECOVERPROOF_REQUIRE_DOCKER") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	small, err := Reduce(file, shopOptions.Services, shopOptions.Env)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.ComposeConfig(context.Background(), dir, small.YAML, shopOptions.Env)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("docker compose config:\n%s", raw)
	got, err := Load(context.Background(), e, "docker-compose.yml", shopOptions)
	if err != nil {
		t.Fatal(err)
	}
	want := wantShop()
	want.Live = []string{filepath.Join(dir, "data")}
	assertApp(t, got, want)

	// Where the live app keeps its files, so that nobody drills those.
	t.Setenv("HOME", "/home/somebody")
	live := filepath.Join(dir, "live.yml")
	if err := os.WriteFile(live, []byte("services: {web: {image: a, volumes: ['./db:/data', '~/up:/up', '../next:/next', '/srv/x:/x']}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Compose reads this one by itself when it looks for its own files.
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.override.yml"), []byte("services: {web: {volumes: ['/srv/other:/other']}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = Load(context.Background(), e, live, Options{Services: []string{"web"}, Database: "/data/app.db", StartEmpty: []string{"web:/up", "web:/next", "web:/x"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(dir, "db"), "/home/somebody/up", filepath.Join(filepath.Dir(dir), "next"), "/srv/x"}; !reflect.DeepEqual(got.Live, want) {
		t.Errorf("live folders %q, want %q", got.Live, want)
	}

	// An app may call its settings what it likes. Were docker told about
	// these, it would look for another machine.
	checkOwnNames(t, e)

	// Compose's own errors can quote the file.
	_, err = e.ComposeConfig(context.Background(), dir, []byte("services: {web: {image: 'a', init: s3cr3t}}"), nil)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("got %v, want an error without the value", err)
	}
}

func TestReadRefuses(t *testing.T) {
	// one is an app with one service, its database mounted, and more fields.
	one := func(fields string) string {
		return `{"name":"x","services":{"web":{"image":"a","volumes":[{"type":"volume","source":"db","target":"/data"}]` + fields + `}}}`
	}
	mounts := func(volumes string) string {
		return `{"name":"x","services":{"web":{"image":"a","volumes":[` + volumes + `]}}}`
	}
	const db = `{"type":"volume","source":"db","target":"/data"}`
	for _, tt := range []struct {
		name, json, want string
		empty            []string
	}{
		{"unknown field", one(`,"privileged":true`), "does not know", nil},
		{"unknown mount option", mounts(`{"type":"volume","source":"db","target":"/data","teleport":1}`), "does not know", nil},
		{"not JSON", "time=... level=warning", "does not know", nil},
		{"service left out", `{"name":"x","services":{}}`, "left it out", nil},
		{"variable without a value", one(`,"environment":{"TOKEN":null}`), "variable TOKEN", nil},
		{"unknown condition", one(`,"depends_on":{"web":{"condition":"service_shiny","required":true}}`), "unknown condition", nil},
		{"circle", one(`,"depends_on":{"web":{"condition":"service_started","required":true}}`), "circle", nil},
		{"dependency not chosen", one(`,"depends_on":{"db":{"condition":"service_started","required":true}}`), "not in app.services", nil},
		{"bad duration", one(`,"healthcheck":{"test":["CMD","x"],"interval":"soon"}`), "healthcheck.interval", nil},
		{"bad health test", one(`,"healthcheck":{"test":["RUN","x"]}`), "healthcheck.test", nil},
		{"database not mounted", mounts(`{"type":"volume","source":"db","target":"/elsewhere"}`), "no mount of the chosen services", []string{"web:/elsewhere"}},
		{"similar path", mounts(`{"type":"volume","source":"db","target":"/dat"}`), "no mount of the chosen services", []string{"web:/dat"}},
		{"database file by itself", mounts(`{"type":"bind","source":"/x/app.db","target":"/data/app.db"}`), "mount its folder", nil},
		{"database in memory", mounts(`{"type":"tmpfs","target":"/data"}`), "cannot hold it", nil},
		{"live folder", mounts(db + `,{"type":"bind","source":"/srv/uploads","target":"/uploads"}`), "no copy of what is mounted at /uploads", nil},
		{"docker socket", mounts(db + `,{"type":"bind","source":"/var/run/docker.sock","target":"/var/run/docker.sock"}`), "no copy", nil},
		{"named pipe", mounts(db + `,{"type":"npipe","source":"x","target":"/p"}`), "no copy", []string{"web:/p"}},
		{"part of a volume", mounts(`{"type":"volume","source":"db","target":"/data","volume":{"subpath":"a"}}`), "part of a volume", nil},
		{"database as empty", one(""), "cannot start empty", []string{"web:/data"}},
		{"nothing there to be empty", one(""), "web:/cahce is not a mount", []string{"web:/cahce"}},
		{"empty mount without its service", mounts(db + `,{"type":"volume","source":"c","target":"/cache"}`), "add web:/cache to", []string{"/cache"}},
		{"single dollar sign", one(`,"user":"a$b"`), "does not know", nil},
		{"mount over everything", mounts(db + `,{"type":"volume","source":"x","target":"/"}`), "no usable path", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Read([]byte(tt.json), nil, Options{Services: []string{"web"}, Database: "/data/app.db", StartEmpty: tt.empty})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "/srv/") {
				t.Error("the error shows a path on the host")
			}
		})
	}
	// The app would see an empty folder and may well start with a new database.
	hidden := func(tmpfs string) error {
		_, err := Read([]byte(`{"name":"x","services":{"web":{"image":"a","tmpfs":["`+tmpfs+`"],"volumes":[{"type":"volume","source":"db","target":"/app"}]}}}`),
			nil, Options{Services: []string{"web"}, Database: "/app/data/app.db"})
		return err
	}
	if err := hidden("/app/data:size=1m"); err == nil || !strings.Contains(err.Error(), "hides app.database") {
		t.Errorf("tmpfs over the database: got %v", err)
	}
	for _, elsewhere := range []string{"/tmp", "/app/dat", "/app/data/cache"} {
		if err := hidden(elsewhere); err != nil {
			t.Errorf("tmpfs at %s: %v", elsewhere, err)
		}
	}
	for _, bad := range []string{"", "/", "data/app.db", "/data/../app.db", "/data/app.db/"} {
		if _, err := Read([]byte(one("")), nil, Options{Services: []string{"web"}, Database: bad}); err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Errorf("database %q: got %v", bad, err)
		}
	}
}

// checkOwnNames loads an app whose settings are named like docker's.
func checkOwnNames(t *testing.T, n Normalizer) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "docker-compose.yml")
	if err := os.WriteFile(name, []byte("services:\n  web:\n    image: app:1\n    env_file: .env\n    environment: [DOCKER_MODE, LD_THEME]\n    volumes: [\"./data:/data\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DOCKER_HOST": "tcp://127.0.0.1:1", "DOCKER_MODE": "init", "COMPOSE_FILE": "/nope", "LD_THEME": "dark", "LD_PRELOAD": "/nope.so", "PATH": "/app/bin"}
	app, err := Load(context.Background(), n, name, Options{Services: []string{"web"}, Env: env, Database: "/data/app.db"})
	if err != nil {
		t.Fatal(err)
	}
	if got := app.Services[0].Env; !reflect.DeepEqual(got, env) {
		t.Errorf("the app got %v, want %v", got, env)
	}
}

// recordCompose answers like docker compose config and keeps what it was told.
type recordCompose struct{ env map[string]string }

func (r *recordCompose) ComposeConfig(_ context.Context, _ string, _ []byte, env map[string]string) ([]byte, error) {
	r.env = env
	return []byte(`{"name":"x","services":{"web":{"image":"app:1","environment":{"DOCKER_MODE":null,"LD_THEME":"dark"},"volumes":[{"type":"bind","source":"/x","target":"/data"}]}}}`), nil
}

// A folder of the machine hides what the image has in its place, and so does
// a volume with "nocopy".
func TestMountsThatHideTheImagesFiles(t *testing.T) {
	app, err := Read([]byte(`{"services": {"web": {"image": "a", "volumes": [
		{"type": "bind", "source": "/srv/db", "target": "/data"},
		{"type": "bind", "source": "/srv/conf", "target": "/conf"},
		{"type": "volume", "source": "named", "target": "/named", "volume": {}},
		{"type": "volume", "source": "bare", "target": "/bare", "volume": {"nocopy": true}},
		{"type": "bind", "source": "/srv/files", "target": "/files"}]}}}`), nil, Options{
		Services: []string{"web"}, Database: "/data/app.db", StartEmpty: []string{"web:/conf", "web:/named", "web:/bare"}, Restore: []string{"web:/files"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range app.Services[0].Mounts {
		got[m.Target] = m.NoCopy
	}
	if want := map[string]bool{"/data": true, "/conf": true, "/named": false, "/bare": true, "/files": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDockerIsNotSteeredByTheAppsVariables(t *testing.T) {
	r := &recordCompose{}
	checkOwnNames(t, r)
	if want := map[string]string{"LD_THEME": "dark"}; !reflect.DeepEqual(r.env, want) {
		t.Errorf("docker compose was told %v, want %v", r.env, want)
	}
}

type fakeCompose struct{ err error }

func (f fakeCompose) ComposeConfig(context.Context, string, []byte, map[string]string) ([]byte, error) {
	return nil, f.err
}

func TestLoadChecksTheFileFirst(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.yml")
	if err := os.WriteFile(big, make([]byte, maxFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	risky := filepath.Join(dir, "risky.yml")
	if err := os.WriteFile(risky, []byte("services: {web: {image: a, privileged: true}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	reached := errors.New("docker compose was run")
	for _, name := range []string{big, risky, dir, filepath.Join(dir, "missing.yml")} {
		if _, err := Load(context.Background(), fakeCompose{reached}, name, Options{Services: []string{"web"}}); err == nil || errors.Is(err, reached) {
			t.Errorf("%s: got %v, want a refusal before docker compose runs", filepath.Base(name), err)
		}
	}
}
