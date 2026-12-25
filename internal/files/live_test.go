package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckNotLive(t *testing.T) {
	top := t.TempDir()
	for _, d := range []string{"srv/app/data/uploads", "srv/app/data-backup", "backups/today"} {
		if err := os.MkdirAll(filepath.Join(top, filepath.FromSlash(d)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(top, "srv", "app", "data", "backup.zip")
	if err := os.WriteFile(archive, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := func(p string) string { return filepath.Join(top, filepath.FromSlash(p)) }
	live := []string{at("nowhere"), at("srv/app/data")}
	for _, ok := range []string{"backups/today", "srv/app/data-backup", "srv/app/data/backup.zip", "missing"} {
		if err := CheckNotLive(at(ok), live); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"srv/app/data", "srv/app/data/uploads", "srv/app", "srv/app/data/../data"} {
		wantError(t, CheckNotLive(at(bad), live), "the live app uses")
	}
	wantError(t, CheckNotLive(at("backups/today"), []string{""}), "cannot tell where")
	// The same folder by another name.
	link(t, at("srv/app/data"), at("backups/latest"))
	wantError(t, CheckNotLive(at("backups/latest"), live), "the live app uses")
	wantError(t, CheckNotLive(at("srv/app/data"), []string{at("backups/latest")}), "the live app uses")
}
