package drill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// link makes name point to target, or skips the test where that isn't
// allowed (Windows needs a special right for it).
func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot make a link here: %v", err)
	}
}

// A backup path is often a link such as latest.db. SQLite keeps -wal and
// -journal files beside the real file, not beside the link.
func TestLinkedBackup(t *testing.T) {
	tests := []struct {
		name    string
		sidecar string // where the extra file is, or "" for none
		detail  string
	}{
		{"no extra files", "", ""},
		{"wal beside the real file", "real/app.db-wal", "found app.db-wal"},
		{"journal beside the real file", "real/app.db-journal", "found app.db-journal"},
		{"wal beside the link", "latest.db-wal", "found latest.db-wal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
				t.Fatal(err)
			}
			db := appDB(t, filepath.Join(dir, "real"))
			// Two links in a row, the first with a relative target.
			link(t, filepath.Join("real", filepath.Base(db)), filepath.Join(dir, "today.db"))
			latest := filepath.Join(dir, "latest.db")
			link(t, filepath.Join(dir, "today.db"), latest)
			if tt.sidecar != "" {
				if err := os.WriteFile(filepath.Join(dir, tt.sidecar), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			r, _ := runDrill(t, baseConfig(latest))
			if r.Source.Path != latest {
				t.Errorf("the report must name the configured path, got %s", r.Source.Path)
			}
			if tt.sidecar == "" {
				if !r.Passed() {
					t.Fatalf("a good backup behind a link must pass: %v", r.Errors)
				}
				return
			}
			c := check(t, r, "precheck.sidecar_files")
			if r.Passed() || c.Status != report.Fail || !strings.Contains(c.Detail, tt.detail) {
				t.Fatalf("report %s, check %+v, want a failure with %q", r.Status, c, tt.detail)
			}
		})
	}
}

// The link is followed once: moving it during a drill must not change which
// file the later steps read.
func TestMovedLinkKeepsTheFile(t *testing.T) {
	dir := t.TempDir()
	db, latest := appDB(t, dir), filepath.Join(dir, "latest.db")
	link(t, db, latest)
	src, err := statBackup(latest)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(db)
	if err != nil {
		t.Fatal(err)
	}
	if src.path != want {
		t.Errorf("path %s, want the real file %s", src.path, want)
	}
}

func TestLinkToNothing(t *testing.T) {
	latest := filepath.Join(t.TempDir(), "latest.db")
	link(t, "gone.db", latest)
	if _, err := statBackup(latest); err == nil || !strings.Contains(err.Error(), "backup file not found: "+latest) {
		t.Fatalf("got %v", err)
	}
}
