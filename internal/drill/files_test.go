package drill

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

const listDocs = "SELECT 'docs/' || name, sha FROM docs"

// docsDB is a database that lists two files.
func docsDB(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "backup.db")
	makeDB(t, p, "CREATE TABLE docs (name TEXT, sha TEXT, size INTEGER)",
		fmt.Sprintf("INSERT INTO docs VALUES ('secret-bill', '%s', 2), ('été/secret-note', '%s', 5)", sum("42"), sum("hello")))
	return p
}

// folder makes a files backup.
func folder(t *testing.T, content map[string]string) string {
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
	return dir
}

var goodDocs = map[string]string{"docs/secret-bill": "42", "docs/été/secret-note": "hello", "thumbs/1": "not listed"}

// state is every file under dir with its hash and times.
func state(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		hash := ""
		if !d.IsDir() {
			hash = fileHash(t, p)
		}
		_, err = fmt.Fprintln(&b, p, fi.Mode(), fi.ModTime(), hash)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func filesConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	return &config.Config{
		Drill: "files", Source: config.Source{Type: "sqlite", Path: docsDB(t)}, Timeout: config.Duration(time.Minute),
		Files: []config.Files{{Name: "documents", Path: path, MinFiles: 3, ListedBy: listDocs, MaxSize: 1 << 20, MaxFiles: 100}},
	}
}

func assertNoNames(t *testing.T, r *report.Report) {
	t.Helper()
	var b strings.Builder
	if err := r.WriteJSON(&b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "secret") {
		t.Errorf("the report has the name of a file:\n%s", b.String())
	}
}

func TestFilesDrillPasses(t *testing.T) {
	good := folder(t, goodDocs)
	before := state(t, good)
	r, sandboxes := runDrill(t, filesConfig(t, good))
	if !r.Passed() {
		t.Fatalf("errors: %v", r.Errors)
	}
	if state(t, good) != before {
		t.Error("the files backup changed")
	}
	if left, _ := os.ReadDir(sandboxes); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	for name, want := range map[string]string{
		"precheck.files.documents": "ok", "restore.files.documents": "3 file(s), 17 bytes",
		"files.documents.min_files": "3 file(s)", "files.documents.listed": "2 listed file(s) found, with the right SHA-256",
	} {
		if got := check(t, r, name).Detail; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	f := r.Files[0]
	if f.Name != "documents" || f.Path != good || *f.FileCount != 3 || *f.FileBytes != 17 || f.SizeBytes != nil || f.SHA256 != "" || f.LeftOutHidden != nil || f.RestoredTo != "" {
		t.Errorf("unexpected evidence: %+v", f)
	}
	r.Files[0].Path = ""
	assertNoNames(t, r)
}

func TestFilesDrillReadsArchives(t *testing.T) {
	data := tarGz(t, "docs/a", "42")
	local := filepath.Join(t.TempDir(), "media.tar.gz")
	if err := os.WriteFile(local, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m, url := newMiniS3(t)
	m.put("media/new.tar.gz", data, now)
	src := filesSource(url, "")
	src.Prefix, src.Pattern = "media/", "*.tar.gz"

	c := filesConfig(t, local)
	c.Files[0].MinFiles, c.Files[0].ListedBy = 1, ""
	other := c.Files[0]
	other.Name, other.Path, other.S3 = "remote", "", src
	c.Files = append(c.Files, other)
	r, _ := runS3(t, c, goodEnv)
	if !r.Passed() {
		t.Fatalf("errors: %v", r.Errors)
	}
	for i, path := range []string{local, "s3://" + testBucket + "/media/new.tar.gz"} {
		f := r.Files[i]
		if f.Path != path || f.SHA256 != sum(string(data)) || *f.SizeBytes != int64(len(data)) || *f.FileCount != 1 || f.ModifiedAt == "" || (i == 1) != (f.ETag == etag(data)) {
			t.Errorf("unexpected evidence: %+v", f)
		}
	}
	if got := check(t, r, "precheck.files.remote").Detail; !strings.Contains(got, "newest of 1") {
		t.Errorf("got %q", got)
	}
	c.Files[1].S3.MaxSize = config.Size(len(data) - 1)
	if r, _ = runS3(t, c, goodEnv); r.Passed() || !strings.Contains(check(t, r, "precheck.files.remote").Detail, "more than max_size") {
		t.Error("an archive over max_size must fail before it is downloaded")
	}
	if r, _ = runS3(t, c, envWith(nil)); r.Passed() || !strings.Contains(check(t, r, "precheck.files.remote").Detail, "AWS_ACCESS_KEY_ID") {
		t.Error("a drill without credentials must fail")
	}
}

func TestFilesDrillFails(t *testing.T) {
	without := func(name, data string) map[string]string {
		out := map[string]string{}
		for k, v := range goodDocs {
			out[k] = v
		}
		delete(out, name)
		if data != "" {
			out[name] = data
		}
		return out
	}
	const list, few = "files.documents.listed", "files.documents.min_files"
	for _, tt := range []struct {
		name        string
		content     map[string]string
		change      func(*config.Config)
		fails, want string
		notRun      []string
	}{
		{"lost file", without("docs/secret-bill", ""), nil, list, "1 missing", nil},
		{"changed file", without("docs/secret-bill", "43"), nil, list, "1 with another checksum", nil},
		{"cut off file", without("docs/été/secret-note", "hel"), func(c *config.Config) {
			c.Files[0].ListedBy = "SELECT 'docs/' || name, size FROM docs"
		}, list, "1 of another size", nil},
		{"too few", without("thumbs/1", ""), nil, few, "2 file(s), want at least 3", nil},
		{"database lists nothing", goodDocs, func(c *config.Config) { c.Files[0].ListedBy += " WHERE 0" }, list, "lists no files", nil},
		{"query that writes", goodDocs, func(c *config.Config) { c.Files[0].ListedBy = "DELETE FROM docs RETURNING name" }, list, "", nil},
		{"too large", goodDocs, func(c *config.Config) { c.Files[0].MaxSize = 16 }, "restore.files.documents", "more than 16 bytes", []string{list, few}},
		{"too many", goodDocs, func(c *config.Config) { c.Files[0].MaxFiles = 2 }, "restore.files.documents", "more than 2 files", []string{list, few}},
		{"empty", map[string]string{}, nil, "restore.files.documents", "holds no files", []string{list, few}},
		{"not there", goodDocs, func(c *config.Config) { c.Files[0].Path += "-gone" }, "precheck.files.documents", "not found", []string{list, few, "data.integrity"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := filesConfig(t, folder(t, tt.content))
			if tt.change != nil {
				tt.change(c)
			}
			r, sandboxes := runDrill(t, c)
			if got := check(t, r, tt.fails); r.Passed() || got.Status != report.Fail || !strings.Contains(got.Detail, tt.want) {
				t.Errorf("%s = %s %q, want a failure with %q", tt.fails, got.Status, got.Detail, tt.want)
			}
			for _, name := range tt.notRun {
				if got := check(t, r, name); got.Status != report.Fail || !strings.HasPrefix(got.Detail, "not run") {
					t.Errorf("%s = %s %q, want not run", name, got.Status, got.Detail)
				}
			}
			if left, _ := os.ReadDir(sandboxes); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
			r.Files[0].Path = ""
			assertNoNames(t, r)
		})
	}
	// The database's own precheck fails first.
	c := filesConfig(t, folder(t, goodDocs))
	c.Source.Path += "-gone"
	r, _ := runDrill(t, c)
	if got := check(t, r, list); got.Status != report.Fail || len(r.Files) != 1 || r.Files[0].FileCount != nil {
		t.Errorf("got %+v, %+v", got, r.Files)
	}
}

// A Mac's tar can add a file for each real one, which must not hide a loss.
func TestFilesDrillMacExtras(t *testing.T) {
	const extra = "\x00\x05\x16\x07\x00\x02\x00\x00"
	c := filesConfig(t, folder(t, map[string]string{"docs/1": "one", "docs/._1": extra, "._docs": extra}))
	c.Files[0].ListedBy, c.Files[0].MinFiles = "", 1
	r, _ := runDrill(t, c)
	if got := check(t, r, "files.documents.min_files").Detail; !r.Passed() || got != "1 file(s), not counting 2 that a Mac added" {
		t.Errorf("got %q, %v", got, r.Errors)
	}
	c.Files[0].MinFiles = 2
	r, _ = runDrill(t, c)
	if got := check(t, r, "files.documents.min_files").Detail; r.Passed() || got != "1 file(s), not counting 2 that a Mac added, want at least 2" {
		t.Errorf("got %q", got)
	}
}

// A drill that is stopped must not say that files are there.
func TestFilesDrillInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := Run(ctx, filesConfig(t, folder(t, goodDocs)), Options{TempDir: t.TempDir()})
	if got := check(t, r, "files.documents.listed"); got.Status != report.Fail {
		t.Errorf("got %+v", got)
	}
}
