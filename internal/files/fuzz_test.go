package files

import (
	"archive/tar"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whatever an archive holds, reading it stays in its directory and within
// its limits, and what comes out has clean names.
func FuzzReadArchive(f *testing.F) {
	plain := makeTar(f, entry{name: "a/"}, entry{name: "a/b", data: "one"}, entry{name: strings.Repeat("long/", 30) + "c", data: "two"})
	f.Add(plain)
	f.Add(zipped(f, plain))
	f.Add(makeTar(f, entry{name: "../a", data: "x"}, entry{name: "l", kind: tar.TypeSymlink}))
	f.Add(makeZip(f, zipFile("a/", ""), zipFile("a/b", "one"), zipFile(`..\c`, "two")))
	limits := Limits{Bytes: 4096, Entries: 20}
	f.Fuzz(func(t *testing.T, data []byte) {
		top := t.TempDir()
		dir := filepath.Join(top, "in")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s, err := newStore(dir, limits)
		if err != nil {
			t.Fatal(err)
		}
		var set *Set
		if err = s.readArchive(context.Background(), bytes.NewReader(data), int64(len(data))); err == nil {
			set, err = s.finish()
		}

		if entries, rerr := os.ReadDir(top); rerr != nil || len(entries) != 1 {
			t.Fatalf("something was written outside: %v, %v", entries, rerr)
		}
		var onDisk int64
		werr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			if !d.IsDir() && !fi.Mode().IsRegular() {
				t.Errorf("%s was made", fi.Mode())
			}
			if !d.IsDir() {
				onDisk += fi.Size()
			}
			return nil
		})
		if werr != nil {
			t.Fatal(werr)
		}
		// One byte more shows that there is too much.
		if onDisk > limits.Bytes+1 {
			t.Fatalf("%d bytes were written", onDisk)
		}
		if err != nil {
			return
		}
		if len(set.Files) == 0 || len(set.Files)+len(set.Folders) > limits.Entries || set.Bytes != onDisk {
			t.Fatalf("got %d files, %d folders, %d bytes, %d on disk", len(set.Files), len(set.Folders), set.Bytes, onDisk)
		}
		names := append([]string{}, set.Folders...)
		for _, file := range set.Files {
			names = append(names, file.Name)
		}
		for _, n := range names {
			if !fs.ValidPath(strings.ToValidUTF8(n, "?")) || n == "." {
				t.Errorf("the name %q got through", n)
			}
		}
	})
}
