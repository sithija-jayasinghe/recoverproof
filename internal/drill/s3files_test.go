package drill

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

var fileLimits = files.Limits{Bytes: 1 << 20, Entries: 100}

// tarGz is an archive with one file.
func tarGz(t *testing.T, name, data string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	_, err := io.WriteString(w, data)
	if err != nil || w.Close() != nil || z.Close() != nil {
		t.Fatal("cannot make an archive")
	}
	return b.Bytes()
}

func zipped(t *testing.T, name, data string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, data); err != nil || z.Close() != nil {
		t.Fatal("cannot make an archive")
	}
	return b.Bytes()
}

func filesSource(endpoint, key string) *config.S3Source {
	return &config.S3Source{Endpoint: endpoint, Region: "us-east-1", Bucket: testBucket, Key: key, MaxSize: 1 << 20}
}

// readFrom reads a files backup the way a drill will, into a new folder.
func readFrom(t *testing.T, src *config.S3Source, env func(string) string, limits files.Limits) (*files.Set, picked, string, error) {
	t.Helper()
	dir := t.TempDir()
	c, err := newS3Client(src, env)
	if err != nil {
		return nil, picked{}, dir, err
	}
	obj, note, err := findObject(context.Background(), c, src)
	if err != nil {
		return nil, picked{}, dir, err
	}
	set, err := readS3Files(context.Background(), c, src, obj, dir, limits)
	return set, picked{obj, note}, dir, err
}

type picked struct {
	s3.Object
	note string
}

func TestS3FilesAreRead(t *testing.T) {
	m, url := newMiniS3(t)
	old, latest := tarGz(t, "a/bill", "old"), zipped(t, "a/bill", "forty-two")
	m.put("media/1.tar.gz", old, now.Add(-time.Hour))
	m.put("media/2.zip", latest, now)
	m.put("media/3.txt", []byte("newer, but no backup"), now.Add(time.Hour))

	newest := filesSource(url, "")
	newest.Prefix, newest.Pattern = "media/", "*.[tz]*[zp]"
	for _, tt := range []struct {
		src        *config.S3Source
		key, data  string
		raw        []byte
		wantPicked bool
	}{
		{filesSource(url, "media/1.tar.gz"), "media/1.tar.gz", "old", old, false},
		{newest, "media/2.zip", "forty-two", latest, true},
	} {
		set, from, dir, err := readFrom(t, tt.src, goodEnv, fileLimits)
		if err != nil {
			t.Fatal(err)
		}
		if from.Key != tt.key || set.SHA256 != sum(string(tt.raw)) || from.Size != int64(len(tt.raw)) || from.ETag != etag(tt.raw) || strings.Contains(from.note, "newest of 2") != tt.wantPicked {
			t.Errorf("unexpected archive: %+v", from)
		}
		if len(set.Files) != 1 || set.Files[0].Name != "a/bill" || set.Files[0].SHA256 != sum(tt.data) {
			t.Fatalf("unexpected files: %+v", set.Files)
		}
		if b, err := os.ReadFile(set.Files[0].Stored); err != nil || string(b) != tt.data {
			t.Errorf("stored %q, %v", b, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "archive")); !os.IsNotExist(err) {
			t.Error("the archive was not removed")
		}
	}
}

func TestS3FilesFail(t *testing.T) {
	good := tarGz(t, "secret-name", strings.Repeat("x", 5000))
	for _, tt := range []struct {
		name   string
		change func(m *miniS3, src *config.S3Source)
		env    func(string) string
		limits files.Limits
		want   string
	}{
		{"missing", func(_ *miniS3, s *config.S3Source) { s.Key = "media/nope" }, goodEnv, fileLimits, "not found"},
		{"nothing matches", func(_ *miniS3, s *config.S3Source) { s.Key, s.Prefix, s.Pattern = "", "media/", "*.zip" }, goodEnv, fileLimits, "no object under"},
		{"no credentials", nil, envWith(nil), fileLimits, "set AWS_ACCESS_KEY_ID"},
		{"wrong key", nil, envWith(map[string]string{envAccessKey: "WHO", envSecretKey: testSecret}), fileLimits, "403"},
		{"server error", func(m *miniS3, _ *config.S3Source) { m.status["media/a"] = 500 }, goodEnv, fileLimits, "500"},
		{"archive too large", func(_ *miniS3, s *config.S3Source) { s.MaxSize = config.Size(len(good) - 1) }, goodEnv, fileLimits, "larger than the allowed"},
		{"no size limit", func(_ *miniS3, s *config.S3Source) { s.MaxSize = 0 }, goodEnv, fileLimits, "larger than the allowed"},
		{"files too large", nil, goodEnv, files.Limits{Bytes: 4999, Entries: 100}, "the files backup"},
		{"cut off", func(m *miniS3, _ *config.S3Source) { m.put("media/a", good[:len(good)/2], now) }, goodEnv, fileLimits, "cut off"},
		{"empty", func(m *miniS3, _ *config.S3Source) { m.put("media/a", nil, now) }, goodEnv, fileLimits, "is empty"},
		{"an error page", func(m *miniS3, _ *config.S3Source) {
			m.put("media/a", []byte(strings.Repeat("<html>sorry</html>", 99)), now)
		}, goodEnv, fileLimits, "is not a tar"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, url := newMiniS3(t)
			m.put("media/a", good, now)
			src := filesSource(url, "media/a")
			if tt.change != nil {
				tt.change(m, src)
			}
			set, _, dir, err := readFrom(t, src, tt.env, tt.limits)
			if err == nil || set != nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, %v, want an error with %q", set, err, tt.want)
			}
			if strings.Contains(err.Error(), "secret-name") || strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), dir) {
				t.Errorf("the error says too much: %v", err)
			}
		})
	}
}
