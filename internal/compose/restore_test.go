package compose

import (
	"reflect"
	"strings"
	"testing"
)

// readWith reads an app with two services: web has the given mounts, and
// worker shares the volume "media".
func readWith(web, tmpfs string, empty, restore []string) (*App, error) {
	return Read([]byte(`{"name":"x","services":{
		"web":{"image":"a","tmpfs":[`+tmpfs+`],"volumes":[`+web+`]},
		"worker":{"image":"a","volumes":[{"type":"volume","source":"media","target":"/work"}]}}}`),
		nil, Options{Services: []string{"web", "worker"}, Database: "/app/data/app.db", StartEmpty: empty, Restore: restore})
}

const (
	dataMount  = `{"type":"bind","source":"/srv/data","target":"/app/data"}`
	mediaMount = `{"type":"volume","source":"media","target":"/app/media/"}`
	logsMount  = `{"type":"volume","source":"logs","target":"/app/data/logs"}`
)

func TestRestorePlaces(t *testing.T) {
	for _, tt := range []struct {
		name, web, tmpfs string
		empty, restore   []string
		want             []Restore
	}{
		{"its own volume", dataMount + "," + mediaMount, "", nil, []string{"web:/app/media"}, []Restore{{"data1", "", nil}}},
		{"as another service sees it", dataMount + "," + mediaMount, "", nil, []string{"worker:/work/a"}, []Restore{{"data1", "a", nil}}},
		{"beside the database", dataMount + "," + mediaMount, "", nil, []string{"web:/app/data/assets", "web:/app/media"}, []Restore{{"data0", "assets", nil}, {"data1", "", nil}}},
		{"around the database", dataMount + "," + mediaMount, "", nil, []string{"web:/app/data", "web:/app/media"}, []Restore{{"data0", "", nil}, {"data1", "", nil}}},
		{"other mounts below", dataMount + "," + logsMount + "," + mediaMount, `"/app/data/tmp/x:size=1m"`, []string{"web:/app/data/logs"}, []string{"web:/app/data", "web:/app/media"}, []Restore{{"data0", "", []string{"logs", "tmp/x"}}, {"data2", "", nil}}},
		{"on the inner mount", dataMount + "," + logsMount + "," + mediaMount, "", nil, []string{"web:/app/data/logs/old", "web:/app/media"}, []Restore{{"data1", "old", nil}, {"data2", "", nil}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app, err := readWith(tt.web, tt.tmpfs, tt.empty, tt.restore)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(app.Restores, tt.want) {
				t.Errorf("got %+v, want %+v", app.Restores, tt.want)
			}
			if app.DatabaseVolume != "data0" || app.DatabasePath != "app.db" || !reflect.DeepEqual(app.Live, []string{"/srv/data"}) {
				t.Errorf("got %+v", app)
			}
			// Both services must have the volume, or one would miss the files.
			if m := app.Services[1].Mounts; len(m) != 1 || m[0].Target != "/work" || m[0].Volume != app.Services[0].Mounts[len(app.Services[0].Mounts)-1].Volume {
				t.Errorf("worker got %+v, web got %+v", m, app.Services[0].Mounts)
			}
		})
	}
}

func TestRestoreRefuses(t *testing.T) {
	part := `{"type":"volume","source":"media","target":"/app/media","volume":{"subpath":"a"}}`
	if _, err := readWith(dataMount+","+part, "", nil, []string{"web:/app/media"}); err == nil || !strings.Contains(err.Error(), "part of a volume") {
		t.Errorf("part of a volume: got %v", err)
	}
	for _, tt := range []struct {
		name, tmpfs    string
		empty, restore []string
		want           string
	}{
		{"not mounted", "", nil, []string{"web:/app/uploads"}, "would lose the files"},
		{"similar path", "", nil, []string{"web:/app/med"}, "would lose the files"},
		{"above the mounts", "", nil, []string{"web:/app"}, "would lose the files"},
		{"in memory", `"/app/media/cache"`, nil, []string{"web:/app/media/cache/x"}, "would lose the files"},
		{"no such service", "", nil, []string{"api:/app/media"}, "not a place in one of the chosen services"},
		{"no service", "", nil, []string{"/app/media"}, "not a place in one of"},
		{"no path", "", nil, []string{"web"}, "not a place in one of"},
		{"odd path", "", nil, []string{"web:/app/media/../data"}, "not a place in one of"},
		{"also empty", "", []string{"web:/app/media"}, []string{"web:/app/media"}, "cannot start empty"},
		{"also empty elsewhere", "", []string{"worker:/work"}, []string{"web:/app/media"}, "files are restored to /work"},
		{"another mount left", "", nil, []string{"web:/app/data/assets"}, "no copy of what is mounted at /app/media"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readWith(dataMount+","+mediaMount, tt.tmpfs, tt.empty, tt.restore)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
		})
	}
}
