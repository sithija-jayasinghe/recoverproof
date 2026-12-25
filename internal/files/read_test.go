package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// contents are the files of a set by name, and its folders with "/".
func contents(t testing.TB, set *Set) map[string]string {
	t.Helper()
	got := map[string]string{}
	var total int64
	for _, f := range set.Files {
		data, err := os.ReadFile(f.Stored)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(data)) != f.Size {
			t.Errorf("%s: %d bytes stored, size says %d", f.Name, len(data), f.Size)
		}
		total += f.Size
		got[f.Name] = string(data)
	}
	if total != set.Bytes {
		t.Errorf("files hold %d bytes, the set says %d", total, set.Bytes)
	}
	for _, d := range set.Folders {
		got[d+"/"] = ""
	}
	return got
}

func wantContents(t *testing.T, set *Set, want map[string]string) {
	t.Helper()
	if got := contents(t, set); !maps.Equal(got, want) {
		t.Errorf("got %.2000q\nwant %.2000q", fmt.Sprint(got), fmt.Sprint(want))
	}
}

// makeFolder writes a small backup with awkward names.
func makeFolder(t testing.TB) (string, map[string]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "backup")
	want := map[string]string{
		"a.txt": "one", "docs/": "", "docs/été 2026.pdf": "two", "docs/.hidden": "", "docs/deep/": "",
		"docs/deep/" + strings.Repeat("long", 40): strings.Repeat("x", 100_000), "empty/": "",
	}
	for name, data := range want {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, want
}

// snapshot describes everything under dir, to see that it did not change.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Not from the entry: Windows lists a folder's old time for a while.
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(&b, p, fi.Mode(), fi.Size(), fi.ModTime())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestReadFolder(t *testing.T) {
	dir, want := makeFolder(t)
	when := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "a.txt"), when, when); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	set, err := Read(context.Background(), dir, t.TempDir(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	wantContents(t, set, want)
	if f := set.Files[0]; f.Name != "a.txt" || !f.ModTime.Equal(when) {
		t.Errorf("got %+v, want a.txt from %s", f, when)
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("the backup changed:\n%s\nbefore:\n%s", after, before)
	}
}

func link(t *testing.T, to, name string) {
	t.Helper()
	if err := os.Symlink(to, name); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
}

// Many backup scripts keep a link to the newest backup.
func TestReadFolderThroughALink(t *testing.T) {
	dir, want := makeFolder(t)
	latest := filepath.Join(t.TempDir(), "latest")
	link(t, dir, latest)
	set, err := Read(context.Background(), latest, t.TempDir(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	wantContents(t, set, want)
}

func TestReadFolderRefuses(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("not in the backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{outside, "a.txt", "docs", "/nowhere"} {
		dir, _ := makeFolder(t)
		link(t, to, filepath.Join(dir, "secret name"))
		_, err := Read(context.Background(), dir, t.TempDir(), roomy)
		wantError(t, err, "is a symbolic link")
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error has the name: %v", err)
		}
	}

	dir, _ := makeFolder(t)
	inside := filepath.Join(dir, "docs", "deep")
	for _, s := range []string{dir, inside} {
		_, err := Read(context.Background(), dir, s, roomy)
		wantError(t, err, "the drill's own directory")
	}
	_, err := Read(context.Background(), filepath.Join(dir, "secret name"), t.TempDir(), roomy)
	wantError(t, err, "not found")
	_, err = Read(context.Background(), t.TempDir(), t.TempDir(), roomy)
	wantError(t, err, "holds no files")
	_, err = Read(context.Background(), dir, t.TempDir(), Limits{Bytes: 1000, Entries: 100})
	wantError(t, err, "more than 1000 bytes")
	_, err = Read(context.Background(), dir, t.TempDir(), Limits{Bytes: 1 << 20, Entries: 3})
	wantError(t, err, "more than 3 files")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = Read(ctx, dir, t.TempDir(), roomy); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want it to stop", err)
	}
}

func TestReadFolderUnreadable(t *testing.T) {
	dir, _ := makeFolder(t)
	name := filepath.Join(dir, "secret name")
	if err := os.WriteFile(name, []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(name); err == nil {
		_ = f.Close()
		t.Skip("this user can read everything")
	}
	_, err := Read(context.Background(), dir, t.TempDir(), roomy)
	wantError(t, err, "cannot be read")
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the error has the name: %v", err)
	}
}

// A live folder can change under the drill's hands.
func TestUnchanged(t *testing.T) {
	name := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(name, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	s := testStore(t, roomy)
	if err := s.unchanged(f, before); err != nil {
		t.Error(err)
	}
	later := before.ModTime().Add(time.Minute)
	if err := os.Chtimes(name, later, later); err != nil {
		t.Fatal(err)
	}
	wantError(t, s.unchanged(f, before), "changed while it was read")
}
