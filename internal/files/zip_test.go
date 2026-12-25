package files

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func makeZip(t testing.TB, headers ...*zip.FileHeader) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, h := range headers {
		data := h.Comment
		h.Comment = ""
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(h.Name, "/") {
			continue
		}
		if _, err := f.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// zipFile is an entry for makeZip, which takes the data from the comment.
func zipFile(name, data string) *zip.FileHeader {
	return &zip.FileHeader{Name: name, Comment: data, Method: zip.Deflate}
}

func withMode(h *zip.FileHeader, m fs.FileMode) *zip.FileHeader { h.SetMode(m); return h }

func TestReadZip(t *testing.T) {
	unixName := withMode(zipFile(`x\y`, "three"), 0o644)
	set, err := readBytes(t, makeZip(t, zipFile("a/", ""), zipFile("a/b", "one"), zipFile(`c\d`, "two"), zipFile("été", ""), unixName), roomy)
	if err != nil {
		t.Fatal(err)
	}
	// A backslash is only between folders if a Windows program wrote it.
	wantContents(t, set, map[string]string{"a/": "", "a/b": "one", "c/d": "two", "été": "", `x\y`: "three"})
}

func TestReadZipRefuses(t *testing.T) {
	good := makeZip(t, zipFile("a", "one"), zipFile("b", strings.Repeat("two", 100)))
	stored := makeZip(t, &zip.FileHeader{Name: "secret", Comment: "some data here", Method: zip.Store})
	damaged := bytes.Replace(stored, []byte("some data"), []byte("same data"), 1)
	locked := bytes.Clone(good)
	locked[bytes.Index(locked, []byte("PK\x01\x02"))+8] |= 1
	odd := bytes.Clone(good)
	odd[bytes.Index(odd, []byte("PK\x01\x02"))+10] = 99
	// The list at the end says the file is smaller than it is.
	liar := bytes.Clone(good)
	liar[bytes.LastIndex(liar, []byte("PK\x01\x02"))+24] = 5
	liar[bytes.LastIndex(liar, []byte("PK\x01\x02"))+25] = 0
	for _, tt := range []struct {
		name string
		data []byte
		want string
	}{
		{"no entries", makeZip(t), "holds no files"},
		{"symbolic link", makeZip(t, withMode(zipFile("secret", "/etc/passwd"), fs.ModeSymlink|0o777)), "entry 1 is a symbolic link"},
		{"device", makeZip(t, withMode(zipFile("secret", ""), fs.ModeDevice|0o600)), "is a device"},
		{"outside", makeZip(t, zipFile("ok", "x"), zipFile("a/../../secret", "x")), `entry 2 has ".."`},
		{"outside, Windows", makeZip(t, zipFile(`..\secret`, "x")), `has ".."`},
		{"absolute", makeZip(t, zipFile("/secret", "x")), "absolute path"},
		{"twice", makeZip(t, zipFile("secret", "x"), zipFile("secret", "y")), "same name"},
		{"encrypted", locked, "entry 1 is encrypted"},
		{"unknown compression", odd, "entry 1 cannot be read"},
		{"damaged file", damaged, "entry 1 cannot be copied"},
		{"wrong size", liar, "entry 2"},
		{"cut off", good[:len(good)-30], "damaged or cut off"},
		{"only the start", good[:40], "damaged or cut off"},
		{"unknown characters", makeZip(t, &zip.FileHeader{Name: "secret\xff", NonUTF8: true, Comment: "x"}), "unknown character set"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readBytes(t, tt.data, roomy)
			wantError(t, err, tt.want)
		})
	}
	// A bomb: small on disk, large when unpacked.
	bomb := makeZip(t, zipFile("a", strings.Repeat("0", 600_000)), zipFile("b", strings.Repeat("0", 600_000)))
	if len(bomb) > 5000 {
		t.Fatalf("the bomb is %d bytes", len(bomb))
	}
	_, err := readBytes(t, bomb, roomy)
	wantError(t, err, "more than 1048576 bytes")
	_, err = readBytes(t, bomb, Limits{Bytes: 5000, Entries: 10})
	wantError(t, err, "more than 5000 bytes")
	// Its list of files is read all at once, before anything is counted.
	_, err = readBytes(t, bomb, Limits{Bytes: 1000, Entries: 10})
	wantError(t, err, "bytes, more than the limit of 1000")
	_, err = readBytes(t, good, Limits{Bytes: 1000, Entries: 1})
	wantError(t, err, "more than 1 files")
}

func TestReadRealZip(t *testing.T) {
	program, err := exec.LookPath("zip")
	if err != nil {
		t.Skip("no zip here")
	}
	dir, want := makeFolder(t)
	name := filepath.Join(t.TempDir(), "backup.zip")
	cmd := exec.Command(program, "-qr", name, ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	set, err := Read(context.Background(), name, t.TempDir(), roomy)
	if err != nil {
		t.Fatal(err)
	}
	wantContents(t, set, want)
}
