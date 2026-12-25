package appdrill

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/dockertest"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
)

// readSet makes a files backup and reads it the way a drill does.
func readSet(t *testing.T, content map[string]string) *files.Set {
	t.Helper()
	dir := t.TempDir()
	for name, data := range content {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set, err := files.Read(context.Background(), dir, t.TempDir(), files.Limits{Bytes: 1 << 20, Entries: 100})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// unpack reads an archive back, and checks that all of it is open to anyone.
func unpack(t *testing.T, l *layout) map[string]string {
	t.Helper()
	var b bytes.Buffer
	if err := l.write(&b); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	r := tar.NewReader(&b)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		if want := map[byte]int64{tar.TypeDir: 0o777, tar.TypeReg: 0o666}[h.Typeflag]; h.Mode != want {
			t.Errorf("%s has mode %o, want %o", h.Name, h.Mode, want)
		}
		if _, twice := got[h.Name]; twice {
			t.Errorf("%s is there twice", h.Name)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = string(data)
	}
}

func TestLayout(t *testing.T) {
	long := strings.Repeat("long", 60)
	odd := "odd\nname"
	if runtime.GOOS == "windows" {
		odd = "odd name" // It cannot have the other one.
	}
	set := readSet(t, map[string]string{
		"db/app.db": "old", "db/app.db-wal": "old", "db/app.db-shm": "old", "db/app.db-journal": "old",
		"db/app.db.bak": "kept", "app.db": "kept too", "logs/today": "hidden", "logs-old/x": "seen",
		"docs/été/" + long: "text", odd: "",
	})
	l := newLayout()
	got, err := l.addSet(set, compose.Restore{Path: "", Hidden: []string{"logs", "tmp"}}, "volume", "volume/db/app.db")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Restored{Files: 5, Bytes: 4 + 8 + 4 + 4, OldDatabase: 4, Hidden: 1}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if err := l.check(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"volume/": "", "volume/db/": "", "volume/db/app.db.bak": "kept", "volume/app.db": "kept too", "volume/logs-old/": "", "volume/logs-old/x": "seen",
		"volume/docs/": "", "volume/docs/été/": "", "volume/docs/été/" + long: "text", "volume/" + odd: "",
	}
	if out := unpack(t, l); !maps.Equal(out, want) {
		t.Errorf("got %q\nwant %q", out, want)
	}

	// In a folder of a volume that has no database.
	l = newLayout()
	if got, err = l.addSet(readSet(t, map[string]string{"app.db": "a file", "a/b": "x"}), compose.Restore{Path: "in/here"}, "volume1", "volume/app.db"); err != nil || got.Files != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if names := slices.Sorted(maps.Keys(unpack(t, l))); !slices.Equal(names, []string{"volume1/", "volume1/in/", "volume1/in/here/", "volume1/in/here/a/", "volume1/in/here/a/b", "volume1/in/here/app.db"}) {
		t.Errorf("got %q", names)
	}
}

func TestGiven(t *testing.T) {
	set := readSet(t, map[string]string{"app.db": "old", "app.db-wal": "old", "logs/a": "x", "docs/a": "kept"})
	app := &compose.App{DatabaseVolume: "data0", DatabasePath: "db/app.db"}
	for _, tt := range []struct {
		at   compose.Restore
		want int
	}{
		{compose.Restore{Volume: "data0", Path: "db", Hidden: []string{"logs"}}, 1},
		{compose.Restore{Volume: "data0"}, 4},
		{compose.Restore{Volume: "data1", Path: "db"}, 4},
	} {
		if got := Given(set, app, tt.at); len(got.Files) != tt.want || tt.want == 1 && (got.Files[0].Name != "docs/a" || got.Bytes != 4) {
			t.Errorf("%+v: got %+v", tt.at, got)
		}
	}
	if len(set.Files) != 4 {
		t.Error("the backup itself must stay as it is")
	}
}

func TestTwoBackupsInOneFolder(t *testing.T) {
	l := newLayout()
	for _, name := range []string{"a/one", "a/two"} {
		if _, err := l.addSet(readSet(t, map[string]string{name: name}), compose.Restore{}, "volume1", "volume/app.db"); err != nil {
			t.Fatal(err)
		}
	}
	if want, got := map[string]string{"volume1/": "", "volume1/a/": "", "volume1/a/one": "a/one", "volume1/a/two": "a/two"}, unpack(t, l); !maps.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCheckBackup(t *testing.T) {
	top := t.TempDir()
	at := func(p string) string { return filepath.Join(top, filepath.FromSlash(p)) }
	for _, d := range []string{"app/data", "docker/volumes/other", "backup"} {
		if err := os.MkdirAll(at(d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e, app := &docker.Engine{DataDir: at("docker")}, &compose.App{Live: []string{at("app/data")}}
	if err := CheckBackup(at("backup"), e, app); err != nil {
		t.Error(err)
	}
	for _, live := range []string{"app/data", "app", "docker/volumes/other"} {
		if err := CheckBackup(at(live), e, app); err == nil {
			t.Errorf("%s: a live folder must be refused", live)
		}
	}
	// An engine that does not say where its data is.
	if err := CheckBackup(at("backup"), &docker.Engine{}, app); err == nil {
		t.Error("an unknown data folder must be refused")
	}
}

func TestLayoutRefuses(t *testing.T) {
	for _, tt := range []struct {
		name   string
		sets   []map[string]string
		hidden []string
		want   string
	}{
		{"only an old database", []map[string]string{{"app.db": "x", "app.db-wal": "x"}}, nil, "nothing for the app"},
		{"only hidden files", []map[string]string{{"logs/a": "x"}}, []string{"logs"}, "nothing for the app"},
		{"the same place twice", []map[string]string{{"secret": "x"}, {"secret": "x"}}, nil, "same place"},
		{"file and folder", []map[string]string{{"secret": "x"}, {"secret/a": "x"}}, nil, "where the app has a folder"},
		{"folder where the database is", []map[string]string{{"app.db/secret": "x"}}, nil, "where the app has a folder"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := newLayout()
			err := l.add(item{name: "volume/app.db"})
			for _, s := range tt.sets {
				if err == nil {
					_, err = l.addSet(readSet(t, s), compose.Restore{Hidden: tt.hidden}, "volume", "volume/app.db")
				}
			}
			if err == nil {
				err = l.check()
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "secret") {
				t.Errorf("got %v, want an error with %q and no names", err, tt.want)
			}
		})
	}
}

func TestWriteChecksEachFile(t *testing.T) {
	for name, change := range map[string]string{"another text": "other", "shorter": "tex", "longer": "texts", "gone": ""} {
		set := readSet(t, map[string]string{"secret": "text"})
		l := newLayout()
		if _, err := l.addSet(set, compose.Restore{}, "volume", "volume/app.db"); err != nil {
			t.Fatal(err)
		}
		want := "changed after it was checked"
		stored := set.Files[0].Stored
		if name == "gone" {
			want = "cannot read the restored data"
			if err := os.Remove(stored); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(stored, []byte(change), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := l.write(io.Discard); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: got %v, want an error with %q", name, err, want)
		}
	}
}

// The files are in the database's own volume and in one that two services
// share. The backup also has an old copy of the database.
func TestStartGivesTheAppItsFiles(t *testing.T) {
	w := newWorld(t)
	name := filepath.Join(t.TempDir(), "docker-compose.yml")
	if err := os.WriteFile(name, []byte(`services:
  web:
    image: ${IMAGE}
    environment: {DATABASE: /app/data/db/notes.db, FILES: /app/data/uploads}
    volumes: ["./data:/app/data", "media:/media"]
    healthcheck: {test: [CMD, /notes, check, "http://127.0.0.1:8000/health"]}
  media:
    image: ${IMAGE}
    environment: {DATABASE: /app/data/db/notes.db, FILES: /srv/media}
    volumes: ["./data:/app/data", "media:/srv/media"]
    depends_on: {web: {condition: service_healthy}}
    entrypoint: [/notes, sleep]
volumes: {media: }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	app, err := compose.Load(ctx, w.engine, name, compose.Options{
		Services: []string{"web", "media"}, Database: "/app/data/db/notes.db", Env: map[string]string{"IMAGE": w.notes},
		Restore: []string{"web:/app/data", "media:/srv/media/in"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(filepath.Dir(name), "data")}; !slices.Equal(app.Live, want) {
		t.Errorf("live folders %q, want %q", app.Live, want)
	}
	long := strings.Repeat("long", 60)
	data := readSet(t, map[string]string{"db/notes.db": "not a database", "db/notes.db-wal": "nor a log", "uploads/bill.txt": "42", "uploads/été/" + long: "deep"})
	media := readSet(t, map[string]string{"photo": "pixels"})
	p := w.project(t)

	run, err := Start(ctx, w.engine, p, app, restored(t), []*files.Set{data, media}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Restored{{Files: 2, Bytes: 6, OldDatabase: 2}, {Files: 1, Bytes: 6}}; !slices.Equal(run.Restored, want) {
		t.Errorf("got %+v, want %+v", run.Restored, want)
	}
	for path, want := range map[string]string{
		"notes/2":                             "note: second, user 1000",
		"files/bill.txt":                      "200 file: 42",
		"files/%C3%A9t%C3%A9/" + long:         "200 file: deep",
		"files/..%2F..%2F..%2Fmedia/in/photo": "200 file: pixels",
		"files/missing":                       "404",
	} {
		if out := dockertest.Run(t, "run", "--rm", "--network", p.ID, w.probe, "/probe", "reach", "http://web:8000/"+path); !strings.Contains(out, want) {
			t.Errorf("/%s: the app answered %s, want %q", path, out, want)
		}
	}
	// It can also add files and change old ones, as an ordinary user.
	for _, path := range []string{"new.txt", "bill.txt"} {
		if out := dockertest.Run(t, "run", "--rm", "--network", p.ID, w.probe, "/probe", "reach", "http://web:8000/save/"+path); !strings.Contains(out, "200") {
			t.Errorf("saving %s: the app answered %s", path, out)
		}
	}
	// What the drill has checked is as it was.
	for _, f := range append(slices.Clone(data.Files), media.Files...) {
		if hashOf(t, f.Stored) != f.SHA256 {
			t.Errorf("%s changed", f.Name)
		}
	}

	if _, err := Start(ctx, w.engine, w.project(t), app, restored(t), []*files.Set{data}, time.Minute); err == nil || !strings.Contains(err.Error(), "1 files backups for 2 places") {
		t.Errorf("one backup too few: got %v", err)
	}
}

func TestCopyErrorsHaveNoNames(t *testing.T) {
	w := newWorld(t)
	p := w.project(t)
	l := newLayout()
	if _, err := l.addSet(readSet(t, map[string]string{"secret": "x"}), compose.Restore{}, "volume", "volume/app.db"); err != nil {
		t.Fatal(err)
	}
	// There is no such container.
	err := l.copyInto(context.Background(), p, p.ID+"-secret")
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "docker did not take it") {
		t.Errorf("got %v, want an error without names", err)
	}
}
