package files

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type entry struct {
	name string
	kind byte
	data string
}

// makeTar writes an archive. Names that end in "/" are folders.
func makeTar(t testing.TB, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.kind, Mode: 0o644, Size: int64(len(e.data))}
		switch {
		case e.kind == tar.TypeSymlink || e.kind == tar.TypeLink:
			h.Linkname = "/etc/passwd"
		case e.kind == 0 && strings.HasSuffix(e.name, "/"):
			h.Typeflag = tar.TypeDir
		case e.kind == 0:
			h.Typeflag = tar.TypeReg
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zipped(t testing.TB, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func readBytes(t testing.TB, data []byte, l Limits) (*Set, error) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "secret name")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := Read(context.Background(), name, t.TempDir(), l)
	if after, rerr := os.ReadFile(name); rerr != nil || !bytes.Equal(after, data) {
		t.Errorf("the backup changed (%v)", rerr)
	}
	if err != nil && strings.Contains(err.Error(), "secret") {
		t.Errorf("the error has a name: %v", err)
	}
	return set, err
}

func TestReadTar(t *testing.T) {
	data := makeTar(t, entry{name: "./"}, entry{name: "./a/"}, entry{name: "./a/b", data: "one"}, entry{name: "c/d", data: strings.Repeat("y", 512)}, entry{name: "e"})
	want := map[string]string{"a/": "", "a/b": "one", "c/d": strings.Repeat("y", 512), "e": ""}
	for name, d := range map[string][]byte{
		"tar":             data,
		"tar.gz":          zipped(t, data),
		"one empty block": data[:len(data)-512],
		"padded":          append(bytes.Clone(data), make([]byte, 20*512)...),
		"gzip in parts":   append(zipped(t, data[:700]), zipped(t, data[700:])...),
	} {
		set, err := readBytes(t, d, roomy)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		wantContents(t, set, want)
	}
}

// The first file's name starts like a bzip2 archive.
func TestReadTarNamedLikeBzip(t *testing.T) {
	set, err := readBytes(t, makeTar(t, entry{name: "BZhello", data: "x"}), roomy)
	if err != nil {
		t.Fatal(err)
	}
	wantContents(t, set, map[string]string{"BZhello": "x"})
}

func TestReadTarRefuses(t *testing.T) {
	good := makeTar(t, entry{name: "a", data: "one"}, entry{name: "b", data: strings.Repeat("z", 1024)})
	badSum := zipped(t, good)
	badSum[len(badSum)-6] ^= 1
	flipped := bytes.Clone(good)
	flipped[1024+10] ^= 1 // in the header of b
	first := func(kind byte) []byte { return makeTar(t, entry{name: "secret", kind: kind}) }
	for _, tt := range []struct {
		name string
		data []byte
		want string
	}{
		{"nothing", nil, "is empty"},
		{"text", []byte(strings.Repeat("just some text\n", 100)), "is not a tar, tar.gz or zip archive"},
		{"short text", []byte("hello"), "cut off"},
		{"no entries", makeTar(t), "holds no files"},
		{"symbolic link", first(tar.TypeSymlink), "entry 1 is a symbolic link"},
		{"hard link", first(tar.TypeLink), "entry 1 is a hard link"},
		{"device", first(tar.TypeBlock), "entry 1 is a device"},
		{"terminal", first(tar.TypeChar), "entry 1 is a device"},
		{"pipe", first(tar.TypeFifo), "entry 1 is a pipe"},
		{"outside", makeTar(t, entry{name: "ok", data: "x"}, entry{name: "../../secret", data: "x"}), `entry 2 has ".."`},
		{"absolute", makeTar(t, entry{name: "/etc/secret", data: "x"}), "absolute path"},
		{"twice", makeTar(t, entry{name: "secret", data: "x"}, entry{name: "./secret", data: "y"}), "same name"},
		{"cut in the header", good[:300], "cut off"},
		{"cut in a file", good[:1024+512+100], "entry 2 is cut off"},
		{"cut between files", good[:1024], "cut off"},
		{"cut after the last file", good[:1024+512+1024], "cut off"},
		{"cut gzip", zipped(t, good)[:60], "cut off"},
		{"gzip without its end", func() []byte { z := zipped(t, good); return z[:len(z)-4] }(), "cut off"},
		{"gzip with a wrong checksum", badSum, "damaged"},
		{"gzip of text", zipped(t, bytes.Repeat([]byte("text"), 1000)), "is not a tar"},
		{"damaged header", flipped, "damaged"},
		{"a second archive after the first", append(bytes.Clone(good), good...), "more data after its end"},
		{"endless padding", zipped(t, append(bytes.Clone(good), make([]byte, maxPadding+1<<20)...)), "too much padding"},
		{"bzip2", []byte("BZh91AY&SY......"), "not supported"},
		{"xz", []byte("\xfd7zXZ\x00......"), "not supported"},
		{"zstd", []byte("\x28\xb5\x2f\xfd......"), "not supported"},
		{"7-Zip", []byte("7z\xbc\xaf\x27\x1c......"), "not supported"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readBytes(t, tt.data, roomy)
			wantError(t, err, tt.want)
		})
	}
	_, err := readBytes(t, zipped(t, makeTar(t, entry{name: "a", data: strings.Repeat("0", 1<<21)})), roomy)
	wantError(t, err, "more than 1048576 bytes")
	_, err = readBytes(t, good, Limits{Bytes: 1 << 20, Entries: 1})
	wantError(t, err, "more than 1 files")
}

func TestReadArchiveStops(t *testing.T) {
	name := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := os.WriteFile(name, zipped(t, makeTar(t, entry{name: "a", data: "x"})), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Read(ctx, name, t.TempDir(), roomy); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want it to stop", err)
	}
}

// What the tar on this machine writes: GNU tar on Linux, bsdtar on macOS.
func TestReadRealTar(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no common tar there")
	}
	program, err := exec.LookPath("tar")
	if err != nil {
		t.Skip("no tar here")
	}
	dir, want := makeFolder(t)
	// Not ustar: tar leaves files with long names out of it.
	formats := []string{"pax"}
	if out, _ := exec.Command(program, "--version").Output(); strings.Contains(string(out), "GNU tar") {
		formats = append(formats, "gnu", "oldgnu")
	}
	for _, format := range formats {
		for _, flags := range []string{"-cf", "-czf"} {
			name := filepath.Join(t.TempDir(), "backup.tar")
			cmd := exec.Command(program, "--format="+format, flags, name, "-C", dir, ".")
			cmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1", "LC_ALL=C.UTF-8")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Logf("tar cannot write this as %s: %s", format, out)
				continue
			}
			set, err := Read(context.Background(), name, t.TempDir(), roomy)
			if err != nil {
				t.Errorf("%s %s: %v", format, flags, err)
				continue
			}
			wantContents(t, set, want)
		}
	}
}
