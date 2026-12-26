package drill

import (
	"context"
	"crypto/md5" // #nosec G501 -- only to make ETags in a fake server, as S3 does.
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

const (
	testBucket = "backups"
	testKeyID  = "AKIDTEST"
	testSecret = "s3cr3t-must-never-appear"
)

// miniS3 is a path-style S3 server for drill tests. Signing itself is
// tested in the s3 package; here it only checks a signature is present.
type miniS3 struct {
	mu       sync.Mutex
	objects  map[string]miniObject
	status   map[string]int
	requests int
	// badDate is a key that is listed with a date nobody can read.
	badDate string
}

type miniObject struct {
	data []byte
	mod  time.Time
}

func newMiniS3(t *testing.T) (*miniS3, string) {
	t.Helper()
	m := &miniS3{objects: map[string]miniObject{}, status: map[string]int{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv.URL
}

func (m *miniS3) put(key string, data []byte, mod time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = miniObject{data, mod}
}

func etag(b []byte) string {
	s := md5.Sum(b) // #nosec G401 -- fake ETag
	return `"` + hex.EncodeToString(s[:]) + `"`
}

func (m *miniS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests++
	if !strings.Contains(r.Header.Get("Authorization"), "Credential="+testKeyID+"/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/"+testBucket+"/")
	if r.URL.Query().Get("list-type") == "2" {
		type content struct {
			Key          string
			LastModified string
			ETag         string
			Size         int
		}
		var res struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []content
		}
		prefix := r.URL.Query().Get("prefix")
		for k, o := range m.objects {
			if strings.HasPrefix(k, prefix) {
				date := o.mod.Format(time.RFC3339)
				if k == m.badDate {
					date = "yesterday"
				}
				res.Contents = append(res.Contents, content{k, date, etag(o.data), len(o.data)})
			}
		}
		_ = xml.NewEncoder(w).Encode(res)
		return
	}
	if code, ok := m.status[key]; ok {
		w.WriteHeader(code)
		return
	}
	o, ok := m.objects[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if im := r.Header.Get("If-Match"); im != "" && im != etag(o.data) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	w.Header().Set("ETag", etag(o.data))
	w.Header().Set("Last-Modified", o.mod.UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(o.data)
	}
}

func s3Config(endpoint string) *config.Config {
	cfg := baseConfig("")
	cfg.Source = config.Source{Type: "sqlite", S3: &config.S3Source{
		Endpoint: endpoint, Region: "auto", Bucket: testBucket, Key: "trace/backup.db", MaxSize: 1 << 30,
	}}
	return cfg
}

func envWith(vals map[string]string) func(string) string {
	return func(k string) string { return vals[k] }
}

var goodEnv = envWith(map[string]string{envAccessKey: testKeyID, envSecretKey: testSecret})

func runS3(t *testing.T, cfg *config.Config, env func(string) string) (*report.Report, string) {
	t.Helper()
	sandboxRoot := t.TempDir()
	r := Run(context.Background(), cfg, Options{Trigger: "test", Now: func() time.Time { return now }, TempDir: sandboxRoot, Getenv: env})
	return r, sandboxRoot
}

func dbBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(appDB(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestS3DrillPasses(t *testing.T) {
	m, url := newMiniS3(t)
	data := dbBytes(t)
	m.put("trace/backup.db", data, now.Add(-2*time.Hour))

	r, sandboxRoot := runS3(t, s3Config(url), goodEnv)
	if !r.Passed() {
		t.Fatalf("want PASS: %v", r.Errors)
	}
	for _, n := range []string{"precheck.credentials", "precheck.object", "precheck.sidecar_files", "restore.download", "restore.sqlite_header", "restore.open", "data.integrity", "data.freshness"} {
		if c := check(t, r, n); c.Status != report.Pass {
			t.Errorf("%s: %s %q", n, c.Status, c.Detail)
		}
	}
	if r.Source.Path != "s3://backups/trace/backup.db" || r.Source.ETag != etag(data) || r.Source.SizeBytes != int64(len(data)) {
		t.Errorf("unexpected source evidence: %+v", r.Source)
	}
	sum := sha256Hex(data)
	if r.Source.SHA256 != sum {
		t.Errorf("report hash %s, want %s", r.Source.SHA256, sum)
	}
	if r.Source.ModifiedAt != "2026-12-21 10:00:00 UTC" {
		t.Errorf("modified_at %q", r.Source.ModifiedAt)
	}
	if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
		t.Errorf("sandbox not cleaned up: %v", left)
	}
}

func TestS3PrefixPicksNewestMatchingObject(t *testing.T) {
	m, url := newMiniS3(t)
	data := dbBytes(t)
	m.put("trace/2026-12-19.db", []byte("old, not even sqlite, but older so never picked"), now.Add(-48*time.Hour))
	m.put("trace/2026-12-21.db", data, now.Add(-1*time.Hour))
	// Newer files that must never win: a checksum and a nested folder.
	m.put("trace/2026-12-21.db.sha256", []byte("abc"), now)
	m.put("trace/old/2026-12-22.db", []byte("nested"), now)

	cfg := s3Config(url)
	cfg.Source.S3.Key = ""
	cfg.Source.S3.Prefix = "trace/"
	cfg.Source.S3.Pattern = "*.db"
	r, _ := runS3(t, cfg, goodEnv)
	if !r.Passed() {
		t.Fatalf("want PASS: %v", r.Errors)
	}
	c := check(t, r, "precheck.object")
	if !strings.Contains(c.Detail, "picked trace/2026-12-21.db, the newest of 2 matching") {
		t.Errorf("precheck.object detail: %q", c.Detail)
	}
	if r.Source.Path != "s3://backups/trace/2026-12-21.db" {
		t.Errorf("source path %q", r.Source.Path)
	}
}

// A listing must not make an older backup look like the newest one.
func TestS3PrefixNeedsDates(t *testing.T) {
	data := dbBytes(t)
	tests := []struct {
		name, badDate string
		older         bool
		pass          bool
	}{
		{"the newest has no usable date", "trace/new.db", true, false},
		{"an older one has no usable date", "trace/old.db", true, false},
		{"another file has no usable date", "trace/notes.txt", true, true},
		{"there is only one to pick", "trace/new.db", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, url := newMiniS3(t)
			m.badDate = tt.badDate
			m.put("trace/new.db", data, now.Add(-time.Hour))
			m.put("trace/notes.txt", []byte("x"), now)
			if tt.older {
				m.put("trace/old.db", data, now.Add(-48*time.Hour))
			}
			cfg := s3Config(url)
			cfg.Source.S3.Key, cfg.Source.S3.Prefix, cfg.Source.S3.Pattern = "", "trace/", "*.db"
			r, _ := runS3(t, cfg, goodEnv)
			c := check(t, r, "precheck.object")
			if tt.pass {
				if !r.Passed() || r.Source.Path != "s3://backups/trace/new.db" {
					t.Fatalf("want a pass with new.db, got %s: %v", r.Source.Path, r.Errors)
				}
				return
			}
			if r.Passed() || c.Status != report.Fail || !strings.Contains(c.Detail, "no usable date for "+tt.badDate) {
				t.Fatalf("report %s, check %+v", r.Status, c)
			}
		})
	}
}

func TestS3Failures(t *testing.T) {
	data := []byte(nil)
	tests := []struct {
		name   string
		setup  func(m *miniS3)
		modify func(c *config.Config)
		env    func(string) string
		failed string
		detail string
	}{
		{
			name:   "no credentials",
			env:    envWith(nil),
			failed: "precheck.credentials", detail: "set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY",
		},
		{
			name:   "object missing",
			failed: "precheck.object", detail: "backup object not found",
		},
		{
			name:   "access denied",
			setup:  func(m *miniS3) { m.status["trace/backup.db"] = http.StatusForbidden },
			failed: "precheck.object", detail: "403",
		},
		{
			name:   "wal beside the backup",
			setup:  func(m *miniS3) { m.put("trace/backup.db-wal", []byte("x"), now) },
			failed: "precheck.sidecar_files", detail: "found backup.db-wal",
		},
		{
			name:   "sidecar check forbidden is not a pass",
			setup:  func(m *miniS3) { m.status["trace/backup.db-journal"] = http.StatusForbidden },
			failed: "precheck.sidecar_files", detail: "cannot check for backup.db-journal",
		},
		{
			name:   "larger than max_size",
			modify: func(c *config.Config) { c.Source.S3.MaxSize = 200 },
			failed: "precheck.object", detail: "more than max_size",
		},
		{
			name:   "not a sqlite file",
			setup:  func(m *miniS3) { m.put("trace/backup.db", []byte(strings.Repeat("not sqlite ", 20)), now) },
			failed: "restore.sqlite_header", detail: "SQLite header",
		},
		{
			name: "no object matches the pattern",
			modify: func(c *config.Config) {
				c.Source.S3.Key, c.Source.S3.Prefix, c.Source.S3.Pattern = "", "trace/", "*.sqlite"
			},
			failed: "precheck.object", detail: `matches "*.sqlite"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, url := newMiniS3(t)
			if data == nil {
				data = dbBytes(t)
			}
			if tt.name != "object missing" {
				m.put("trace/backup.db", data, now.Add(-time.Hour))
			}
			if tt.setup != nil {
				tt.setup(m)
			}
			cfg := s3Config(url)
			if tt.modify != nil {
				tt.modify(cfg)
			}
			env := goodEnv
			if tt.env != nil {
				env = tt.env
			}
			r, sandboxRoot := runS3(t, cfg, env)
			if r.Passed() {
				t.Fatalf("drill should fail: %v", names(r))
			}
			c := check(t, r, tt.failed)
			if c.Status != report.Fail || !strings.Contains(c.Detail, tt.detail) {
				t.Errorf("%s: %s %q, want FAIL containing %q", tt.failed, c.Status, c.Detail, tt.detail)
			}
			if c := check(t, r, "data.integrity"); c.Status != report.Fail || !strings.HasPrefix(c.Detail, "not run") {
				t.Errorf("data.integrity should be recorded as not run, got %s %q", c.Status, c.Detail)
			}
			if left, _ := os.ReadDir(sandboxRoot); len(left) != 0 {
				t.Errorf("sandbox not cleaned up: %v", left)
			}
		})
	}
}

func TestS3NoRequestsWithoutCredentials(t *testing.T) {
	m, url := newMiniS3(t)
	runS3(t, s3Config(url), envWith(nil))
	if m.requests != 0 {
		t.Fatalf("made %d requests without credentials", m.requests)
	}
}

func TestS3SecretNeverInReport(t *testing.T) {
	m, url := newMiniS3(t)
	m.status["trace/backup.db"] = http.StatusForbidden
	r, _ := runS3(t, s3Config(url), goodEnv)
	var b strings.Builder
	if err := r.WriteJSON(&b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), testSecret) {
		t.Fatal("the secret key leaked into the report")
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
