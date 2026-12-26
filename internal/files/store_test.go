package files

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

var roomy = Limits{Bytes: 1 << 20, Entries: 100}

func testStore(t testing.TB, l Limits) *store {
	t.Helper()
	s, err := newStore(t.TempDir(), l)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// put adds files the way a reader does. A name that ends in "/" is a folder.
func put(s *store, names ...string) error {
	for _, n := range names {
		if err := s.next(); err != nil {
			return err
		}
		var err error
		if strings.HasSuffix(n, "/") {
			err = s.folder(n)
		} else {
			err = s.file(n, int64(len(n)), time.Time{}, strings.NewReader(n))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want an error with %q", err, want)
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"a": "a", "./a/b": "a/b", "a//b/./c/": "a/b/c", ".": "", "./": "", "...": "...", "..a/b": "..a/b",
		"with space\n": "with space\n", `a\b`: `a\b`, "é": "é", strings.Repeat("x", 255): strings.Repeat("x", 255),
	} {
		if got, err := cleanName(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"": "no name", "/etc/passwd": "absolute", "//a": "absolute", "..": `".."`, "a/../../b": `".."`, "a/..": `".."`, "./..": `".."`,
		"a\x00b": "zero byte", strings.Repeat("x", 256): "too long", strings.Repeat("x/", 2048): "too long",
	} {
		_, err := cleanName(in)
		wantError(t, err, want)
	}
}

func TestStoreKeepsNamesOffTheDisk(t *testing.T) {
	s := testStore(t, roomy)
	if err := put(s, "b/secret name", "a", "empty/", "B/secret name"); err != nil {
		t.Fatal(err)
	}
	set, err := s.finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Files) != 3 || set.Files[0].Name != "B/secret name" || set.Files[1].Name != "a" || len(set.Folders) != 1 || set.Bytes != 27 {
		t.Errorf("got %+v", set)
	}
	if a := set.Files[1]; a.Size != 1 || a.SHA256 != "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb" {
		t.Errorf("got %+v", a)
	}
	for _, f := range set.Files {
		if data, err := os.ReadFile(f.Stored); err != nil || string(data) != f.Name {
			t.Errorf("stored %q, %v", data, err)
		}
	}
	err = filepath.WalkDir(s.dir, func(p string, _ os.DirEntry, err error) error {
		if strings.Contains(p, "secret") {
			t.Errorf("a name from the backup is on the disk: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStoreRefuses(t *testing.T) {
	small := Limits{Bytes: 10, Entries: 3}
	for _, tt := range []struct {
		name  string
		names []string
		want  string
	}{
		{"nothing", nil, "no files"},
		{"only folders", []string{"a/"}, "no files"},
		{"the same file twice", []string{"a", "./a"}, "entry 2 has the same name"},
		{"file and folder", []string{"a", "a/"}, "a file and a folder"},
		{"file inside a file", []string{"a", "a/b/c"}, "a file and a folder"},
		{"folder inside a file", []string{"a/b/", "a"}, "a file and a folder"},
		{"file without a name", []string{"."}, "no name"},
		{"outside", []string{"a", "../b"}, `entry 2 has ".."`},
		{"too many entries", []string{"a", "b/", "b/", "c"}, "more than 3 files"},
		{"too many bytes in one", []string{"12345678901"}, "more than 10 bytes"},
		{"too many bytes together", []string{"123456", "12345"}, "more than 10 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := testStore(t, small)
			err := put(s, tt.names...)
			if err == nil {
				_, err = s.finish()
			}
			wantError(t, err, tt.want)
		})
	}
	if err := put(testStore(t, small), "12345", "1234/", "67890"); err != nil {
		t.Errorf("exactly at the limits: %v", err)
	}
	if _, err := newStore(t.TempDir(), Limits{}); err == nil {
		t.Error("want an error without limits")
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) {
	return 0, &os.PathError{Op: "read", Path: "/secret name", Err: errors.New("disk trouble")}
}

func TestStoreReadErrors(t *testing.T) {
	s := testStore(t, roomy)
	err := s.file("secret name", 3, time.Time{}, brokenReader{})
	wantError(t, err, "disk trouble")
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the error has the name: %v", err)
	}
	for _, size := range []int64{2, 4} {
		wantError(t, testStore(t, roomy).file("b", size, time.Time{}, io.LimitReader(strings.NewReader("abc"), 3)), "has 3 bytes, but should have")
	}
}

func TestMacExtras(t *testing.T) {
	const extra = "\x00\x05\x16\x07\x00\x02\x00\x00Mac OS X"
	s := testStore(t, roomy)
	want := map[string]bool{}
	for _, f := range []struct {
		name, data string
		extra      bool
	}{
		{"docs/1.txt", "one", false},
		{"docs/._1.txt", extra, true},
		{"._docs", extra, true},
		{"__MACOSX/docs/._1.txt", extra, true},
		{"._uploaded", "a user's own file", false},
		{"._short", "\x00\x05", false},
		{"._empty", "", false},
		{"renamed", extra, false},
		{"._folder/file", extra, false},
	} {
		want[f.name] = f.extra
		if err := s.next(); err != nil {
			t.Fatal(err)
		}
		// One byte at a time, as a slow archive may give them.
		if err := s.file(f.name, int64(len(f.data)), time.Time{}, iotest.OneByteReader(strings.NewReader(f.data))); err != nil {
			t.Fatal(err)
		}
	}
	set, err := s.finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Files) != len(want) {
		t.Errorf("got %d files, want all %d", len(set.Files), len(want))
	}
	for _, f := range set.Files {
		if f.MacExtra != want[f.Name] {
			t.Errorf("%s: MacExtra is %v", f.Name, f.MacExtra)
		}
	}
}
