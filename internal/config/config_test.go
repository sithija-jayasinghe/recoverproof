package config

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const valid = `
drill: trace-db
source:
  type: sqlite
  path: backups/trace.db
checks:
  foreign_keys: true
  min_rows:
    leads: 100
  freshness:
    query: SELECT MAX(created_at) FROM events
    max_age: 2d
  sql:
    - name: no orphan clicks
      query: SELECT COUNT(*) FROM clicks WHERE lead_id IS NULL
      expect: 0
    - name: schema version
      query: SELECT value FROM meta WHERE key = 'schema'
      expect: "v12"
  restore_time_target: 10m
`

func TestParseValid(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Checks.IntegrityEnabled() {
		t.Error("integrity should be on by default")
	}
	if got := time.Duration(c.Checks.Freshness.MaxAge); got != 48*time.Hour {
		t.Errorf("max_age = %v, want 48h", got)
	}
	if c.Checks.Count() != 6 {
		t.Errorf("Count() = %d, want 6", c.Checks.Count())
	}
	if a := c.Checks.SQL[0].Expect; !a.IsInt || a.Int != 0 {
		t.Errorf("expect 0 parsed as %+v", a)
	}
	if a := c.Checks.SQL[1].Expect; a.IsInt || a.String != "v12" {
		t.Errorf("expect v12 parsed as %+v", a)
	}
	if time.Duration(c.Timeout) != defaultTimeout || c.Report.Path != defaultReportPath {
		t.Errorf("defaults not applied: timeout %v, report %q", c.Timeout, c.Report.Path)
	}
}

func TestLoadResolvesPathsAgainstConfigDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "drill.yml")
	if err := os.WriteFile(p, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "backups/trace.db"); c.Source.Path != want {
		t.Errorf("source path %q, want %q", c.Source.Path, want)
	}
	if want := filepath.Join(dir, defaultReportPath); c.Report.Path != want {
		t.Errorf("report path %q, want %q", c.Report.Path, want)
	}
}

const filesAppYAML = "app: {compose_file: c.yml, services: [web], database: /d/a.db, pages: [{name: a, service: web, port: 80, path: /}]}\n"

func filesYAML(entry string) string {
	return "drill: d\nsource: {type: sqlite, path: x.db}\nfiles: [{" + entry + "}]\n"
}

func TestParseFiles(t *testing.T) {
	c, err := Parse([]byte(filesYAML("name: a, path: m.zip, listed_by: SELECT 1, restore_to: 'web:/m'}, {name: b, s3: {region: auto, bucket: b, key: k}, min_files: 2, max_size: 1GB, max_files: 5, restore_to: 'web:/n'") + filesAppYAML))
	if err != nil {
		t.Fatal(err)
	}
	a, b := c.Files[0], c.Files[1]
	if a.MaxSize != defaultMaxSize || a.MaxFiles != defaultMaxFiles || a.Location() != "m.zip" || a.RestoreTo != "web:/m" {
		t.Errorf("got %+v", a)
	}
	if b.MaxSize != b.S3.MaxSize || b.MaxSize == defaultMaxSize || b.MaxFiles != 5 || b.MinFiles != 2 || b.Location() != "s3://b/k" {
		t.Errorf("got %+v", b)
	}
}

// What a drill writes must not end up in a files backup, or replace one.
func TestLoadKeepsOutOfFilesBackups(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "media", "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "media.zip"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := os.Symlink(filepath.Join(dir, "media", "docs"), filepath.Join(dir, "link")) == nil
	for _, tt := range []struct{ backup, report, logs, want string }{
		{"media", "media-report.json", "app.log", ""},
		{"media.zip", "report.json", "app.log", ""},
		{"media", "media/report.json", "app.log", "report.path: is inside a backup"},
		{"media", "report.json", "media/docs/app.log", "app.logs: is inside a backup"},
		{"media", "link/report.json", "app.log", "report.path: is inside a backup"},
		{"media.zip", "media.zip", "app.log", "report.path: would overwrite the backup (files[0].path)"},
	} {
		if strings.HasPrefix(tt.report, "link/") && !linked {
			continue
		}
		p := filepath.Join(dir, "drill.yml")
		text := filesYAML("name: m, path: "+tt.backup+", min_files: 1, restore_to: 'web:/m'") + "report: {path: " + tt.report + "}\n" +
			strings.Replace(filesAppYAML, "app: {", "app: {logs: "+tt.logs+", ", 1)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%+v: got %v", tt, err)
		}
		if err == nil && c.Files[0].Path != filepath.Join(dir, tt.backup) {
			t.Errorf("path is %s", c.Files[0].Path)
		}
	}
}

func TestParseRejects(t *testing.T) {
	base := "drill: d\nsource: {type: sqlite, path: x.db}\n"
	tests := []struct {
		name, yaml, wantErr string
	}{
		{"unknown key", base + "checks: {integrity: true}\nextra: 1\n", "field extra not found"},
		{"unknown nested key", base + "checks: {integrty: true}\n", "field integrty not found"},
		{"app with nothing set", base + "app: {}\n", "app.compose_file: required"},
		{"app without services", base + "app: {compose_file: c.yml}\n", "app.services"},
		{"app without a database", base + "app: {compose_file: c.yml, services: [web]}\n", "app.database"},
		{"app without pages", base + "app: {compose_file: c.yml, services: [web], database: /d/a.db}\n", "app.pages: list at least one"},
		{"page without a name", base + "app: {pages: [{service: web, port: 80, path: /}]}\n", "app.pages[0]: needs a name"},
		{"page name twice", base + "app: {services: [web], pages: [{name: a, service: web, port: 80, path: /}, {name: a, service: web, port: 80, path: /}]}\n", "app.pages[1]: the name is used twice"},
		{"page of another service", base + "app: {services: [web], pages: [{name: a, service: db, port: 80, path: /}]}\n", "service must be one of app.services"},
		{"page without a port", base + "app: {services: [web], pages: [{name: a, service: web, path: /}]}\n", "port must be"},
		{"page path", base + "app: {services: [web], pages: [{name: a, service: web, port: 80, path: health}]}\n", "path must start with /"},
		{"app typo", base + "app: {servcies: [web]}\n", "field servcies not found"},
		{"notify without targets", base + "checks: {integrity: true}\nnotify: {on: always}\n", "set slack_webhook_env or webhook_url_env"},
		{"notify bad on", base + "checks: {integrity: true}\nnotify: {on: sometimes, slack_webhook_env: X}\n", "must be failure or always"},
		{"notify url instead of env name", base + "checks: {integrity: true}\nnotify: {slack_webhook_env: 'https://hooks.slack.com/services/T/B/x'}\n", "not the URL itself"},
		{"notify bad env name", base + "checks: {integrity: true}\nnotify: {webhook_url_env: my-hook}\n", "environment variable name"},
		{"litestream as a type", "drill: d\nsource: {type: litestream, path: x}\n", "use type: sqlite with a source.litestream block"},
		{"litestream and path", "drill: d\nsource: {type: sqlite, path: x.db, litestream: {url: 'file:///b'}}\n", "only one of path, s3 or litestream"},
		{"litestream no url", "drill: d\nsource: {type: sqlite, litestream: {binary: litestream}}\n", "url: required"},
		{"litestream s3 no region", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://b/app'}}\n", "region: required"},
		{"litestream s3 no bucket", "drill: d\nsource: {type: sqlite, litestream: {url: 's3:///app', region: auto}}\n", "give the bucket"},
		{"litestream http endpoint", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://b/app', region: auto, endpoint: 'http://s3.example.com'}}\n", "must use https"},
		{"litestream endpoint in the url", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://b/app?endpoint=http://s3.example.com', region: auto}}\n", "use the endpoint and region settings"},
		{"litestream empty query", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://b/app?', region: auto}}\n", `must not have a "?"`},
		{"litestream port in the url", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://b.s3.example.com:9000/app', region: auto}}\n", "must not have a port"},
		{"litestream file with a query", "drill: d\nsource: {type: sqlite, litestream: {url: 'file:///backups/a?b'}}\n", "write %3F if it is part of a name"},
		{"litestream relative file", "drill: d\nsource: {type: sqlite, litestream: {url: 'file://backups/app'}}\n", "absolute path"},
		{"litestream file with region", "drill: d\nsource: {type: sqlite, litestream: {url: 'file:///b', region: auto}}\n", "only for s3://"},
		{"litestream gcs", "drill: d\nsource: {type: sqlite, litestream: {url: 'gs://b/app'}}\n", `"gs" replicas are not supported yet`},
		{"litestream creds in url", "drill: d\nsource: {type: sqlite, litestream: {url: 's3://key:secret@b/app', region: auto}}\n", "must not contain credentials"},
		{"unknown source type", "drill: d\nsource: {type: oracle, path: x}\n", "unknown type"},
		{"remote path", "drill: d\nsource: {type: sqlite, path: 's3://b/x.db'}\n", "for S3 use the source.s3 block"},
		{"missing path", "drill: d\nsource: {type: sqlite}\n", "set path (a local file), s3"},
		{"path and s3", "drill: d\nsource: {type: sqlite, path: x.db, s3: {region: auto, bucket: b, key: k}}\n", "only one of path, s3 or litestream"},
		{"s3 no region", "drill: d\nsource: {type: sqlite, s3: {bucket: b, key: k}}\n", "region: required"},
		{"s3 no bucket", "drill: d\nsource: {type: sqlite, s3: {region: auto, key: k}}\n", "bucket: required"},
		{"s3 key and prefix", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: k, prefix: p/}}\n", "either key or prefix"},
		{"s3 neither key nor prefix", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b}}\n", "set key (one object) or prefix"},
		{"s3 key is a folder", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: dir/}}\n", "not a folder"},
		{"s3 prefix without pattern", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, prefix: p/}}\n", "pattern: required with prefix"},
		{"s3 bad pattern", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, prefix: p/, pattern: '[x'}}\n", "invalid pattern"},
		{"s3 pattern with key", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: k, pattern: '*.db'}}\n", "only used with prefix"},
		{"s3 http endpoint", "drill: d\nsource: {type: sqlite, s3: {endpoint: 'http://s3.example.com', region: auto, bucket: b, key: k}}\n", "must use https"},
		{"s3 credentials in config", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: k, secret_access_key: x}}\n", "field secret_access_key not found"},
		{"s3 bad size", "drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: k, max_size: lots}}\n", "invalid size"},
		{"files without a name", filesYAML("path: m, min_files: 1"), "files[0].name: must be"},
		{"files without a place", filesYAML("name: m, min_files: 1"), "files[0]: set either path"},
		{"files in two places", filesYAML("name: m, path: m, s3: {region: auto, bucket: b, key: k}, min_files: 1"), "files[0]: set either path"},
		{"files from a URL", filesYAML("name: m, path: 's3://b/m', min_files: 1"), "for S3 use the s3 block"},
		{"files without a check", filesYAML("name: m, path: m"), "set listed_by"},
		{"files with a blank query", filesYAML("name: m, path: m, listed_by: ' '"), "set listed_by"},
		{"files with a negative count", filesYAML("name: m, path: m, listed_by: SELECT 1, min_files: -1"), "min_files: must not be negative"},
		{"files with a negative size", filesYAML("name: m, path: m, min_files: 1, max_files: -1"), "max_files: must be more"},
		{"files with a bad S3 place", filesYAML("name: m, s3: {bucket: b, key: k}, min_files: 1"), "files[0].s3.region: required"},
		{"files with two limits", filesYAML("name: m, s3: {region: auto, bucket: b, key: k, max_size: 1GB}, min_files: 1"), "use files[0].max_size"},
		{"files with a secret", filesYAML("name: m, s3: {region: auto, bucket: b, key: k, secret_access_key: x}, min_files: 1"), "field secret_access_key not found"},
		{"files for no app", filesYAML("name: m, path: m, min_files: 1, restore_to: 'web:/m'"), "only for a drill with an app"},
		{"files twice", filesYAML("name: m, path: m, min_files: 1}, {name: m, path: n, min_files: 1"), "used twice"},
		{"files not given to the app", filesYAML("name: m, path: m, min_files: 1") + filesAppYAML, "files[0].restore_to: say where"},
		{"files for another service", filesYAML("name: m, path: m, min_files: 1, restore_to: 'db:/m'") + filesAppYAML, "files[0].restore_to: say where"},
		{"files without a path in the app", filesYAML("name: m, path: m, min_files: 1, restore_to: web") + filesAppYAML, "files[0].restore_to: say where"},
		{"bad drill name", "drill: 'My Drill'\nsource: {type: sqlite, path: x.db}\n", "drill: must be"},
		{"no checks", base + "checks: {integrity: false}\n", "no checks enabled"},
		{"negative min rows", base + "checks: {min_rows: {t: -1}}\n", "must be 0 or more"},
		{"freshness without max age", base + "checks: {freshness: {query: 'SELECT 1'}}\n", "max_age: required"},
		{"bad duration", base + "checks: {restore_time_target: soon}\n", "invalid duration"},
		{"sql without expect", base + "checks: {sql: [{name: a, query: 'SELECT 1'}]}\n", "expect: required"},
		{"sql duplicate name", base + "checks: {sql: [{name: a, query: 'SELECT 1', expect: 1}, {name: a, query: 'SELECT 1', expect: 1}]}\n", "used twice"},
		{"sql float expect", base + "checks: {sql: [{name: a, query: 'SELECT 1', expect: 1.5}]}\n", "whole number or text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.yaml))
			if err == nil {
				t.Fatalf("expected an error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q does not contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseNotify(t *testing.T) {
	c, err := Parse([]byte("drill: d\nsource: {type: sqlite, path: x.db}\nnotify:\n  slack_webhook_env: RECOVERPROOF_SLACK_WEBHOOK\n  webhook_url_env: HOOK_2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Notify.On != NotifyOnFailure || c.Notify.SlackWebhookEnv != "RECOVERPROOF_SLACK_WEBHOOK" || c.Notify.WebhookURLEnv != "HOOK_2" {
		t.Fatalf("unexpected notify config: %+v", c.Notify)
	}
}

// Every example config must keep loading, so a release never breaks them.
func TestExamplesLoad(t *testing.T) {
	files, err := filepath.Glob("../../examples/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example configs found: %v", err)
	}
	files = append(files, "../../examples/flask-app/drill.yml")
	for _, f := range files {
		if _, err := Load(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestLoadApp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "drill.yml")
	if err := os.WriteFile(p, []byte(`drill: d
source: {type: sqlite, path: x.db}
app:
  compose_file: docker-compose.yml
  services: [web]
  env_file: drill.env
  logs: app.log
  database: /app/data/app.db
  start_empty: ["web:/cache"]
  pages:
    - {name: health, service: web, port: 8000, path: /health}
    - {name: login, service: web, port: 8000, path: /, status: 302, headers: {Host: app.example}}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	a := c.App
	if a.ComposeFile != filepath.Join(dir, "docker-compose.yml") || a.EnvFile != filepath.Join(dir, "drill.env") || a.Logs != filepath.Join(dir, "app.log") {
		t.Errorf("paths must be next to the config: %+v", a)
	}
	if time.Duration(a.ReadyWithin) != defaultReady || a.Pages[0].Status != 200 || a.Pages[1].Status != 302 {
		t.Errorf("unexpected defaults: %+v", a)
	}
	if got := a.Pages[1].Smoke(); got.Headers["Host"] != "app.example" || got.Port != 8000 {
		t.Errorf("unexpected page: %+v", got)
	}
}

func TestParseLitestreamSource(t *testing.T) {
	c, err := Parse([]byte("drill: d\nsource:\n  type: sqlite\n  litestream:\n    url: s3://backups/app\n    endpoint: https://acc.r2.cloudflarestorage.com\n    region: auto\n"))
	if err != nil {
		t.Fatal(err)
	}
	l := c.Source.Litestream
	if !l.IsS3() || l.MaxSize != defaultMaxSize || l.Binary != "" {
		t.Fatalf("unexpected litestream source: %+v", l)
	}
	for _, u := range []string{"s3://b/a%3Fb", "s3://b.with.dots/app"} {
		if _, err := Parse([]byte("drill: d\nsource: {type: sqlite, litestream: {url: '" + u + "', region: auto}}\n")); err != nil {
			t.Errorf("%s must be accepted: %v", u, err)
		}
	}
	if _, err := Parse([]byte("drill: d\nsource: {type: sqlite, litestream: {url: 'file:///backups/a%3Fb'}}\n")); err != nil {
		t.Errorf("a folder with a question mark must be accepted: %v", err)
	}
	if c, err = Parse([]byte("drill: d\nsource: {type: sqlite, litestream: {url: 'file:///var/backups/app', binary: /opt/litestream}}\n")); err != nil || c.Source.Litestream.IsS3() {
		t.Fatalf("file replica: %v %+v", err, c)
	}
}

func TestParseS3Source(t *testing.T) {
	c, err := Parse([]byte(`
drill: r2-drill
source:
  type: sqlite
  s3:
    endpoint: https://acc.r2.cloudflarestorage.com
    region: auto
    bucket: backups
    prefix: trace/
    pattern: "*.db"
    max_size: 2GiB
`))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Source.S3
	if !s.PathStyleEnabled() || s.MaxSize != 2<<30 || s.Location() != "s3://backups/trace/*.db" {
		t.Fatalf("unexpected s3 source: %+v path_style=%v", s, s.PathStyleEnabled())
	}
	// Defaults for AWS: virtual-hosted URLs and a 10 GiB cap.
	c, err = Parse([]byte("drill: d\nsource: {type: sqlite, s3: {region: eu-west-1, bucket: b, key: x.db}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Source.S3.PathStyleEnabled() || c.Source.S3.MaxSize != defaultMaxSize {
		t.Fatalf("unexpected defaults: %+v", c.Source.S3)
	}
}

func TestLoadDoesNotTouchS3Keys(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "drill.yml")
	if err := os.WriteFile(p, []byte("drill: d\nsource: {type: sqlite, s3: {region: auto, bucket: b, key: x.db}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Source.S3.Key != "x.db" || c.Source.Path != "" {
		t.Fatalf("an S3 key must not be joined to the config directory: %+v", c.Source)
	}
}

func TestParseSize(t *testing.T) {
	ok := map[string]int64{"100": 100, "100B": 100, "5MB": 5e6, "2GiB": 2 << 30, "1 TB": 1e12, "3kib": 3 << 10}
	for in, want := range ok {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "-5MB", "MB", "1.5GB", "5PB", "99999999999TB"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) should fail", bad)
		}
	}
}

// A second YAML document used to be ignored, so its checks never ran and the
// drill could pass without them.
func TestParseRejectsMoreThanOneDocument(t *testing.T) {
	base := "drill: d\nsource: {type: sqlite, path: x.db}\n"
	for name, extra := range map[string]string{
		"checks after a separator":   "---\nchecks: {min_rows: {leads: 999}}\n",
		"empty second document":      "---\n",
		"broken second document":     "---\nchecks: {min_rows\n",
		"document after an end mark": "...\n---\ndrill: other\n",
	} {
		if _, err := Parse([]byte(base + extra)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	for name, ok := range map[string]string{
		"leading separator": "---\n" + base,
		"end mark":          base + "...\n",
		"trailing comment":  base + "# the end\n",
	} {
		if _, err := Parse([]byte(ok)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A setting with nothing after it must not quietly switch a check off.
func TestParseRejectsEmptySettings(t *testing.T) {
	const base = "drill: d\nsource: {type: sqlite, path: x.db}\n"
	const app = base + "app:\n  compose_file: c.yml\n  services: [web]\n  database: /data/app.db\n  pages:\n    - name: p\n      service: web\n      port: 80\n      path: /\n"
	for name, tt := range map[string]struct{ text, want string }{
		"app":             {base + "app:\n", "line 3: app has no value"},
		"notify":          {base + "notify:\n", "notify has no value"},
		"checks":          {base + "checks:\n", "checks has no value"},
		"freshness":       {base + "checks:\n  freshness:\n", "line 4: checks.freshness has no value"},
		"sql":             {base + "checks:\n  sql: null\n", "checks.sql has no value"},
		"foreign keys":    {base + "checks:\n  foreign_keys: ~\n", "checks.foreign_keys has no value"},
		"rows of a table": {base + "checks:\n  min_rows:\n    leads:\n", "checks.min_rows.leads has no value"},
		"files":           {base + "files:\n", "files has no value"},
		"empty files":     {base + "files: []\n", "files is empty"},
		"list of files":   {base + "files: [{name: m, path: m, min_files: 1, listed_by: }]\n", "files[0].listed_by has no value"},
		"text of a page":  {app + "      contains:\n", "app.pages[0].contains has no value"},
	} {
		if _, err := Parse([]byte(tt.text)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want %q", name, err, tt.want)
		}
	}
	for name, text := range map[string]string{
		"everything filled in": app + "      contains: hello\n",
		"no optional parts":    base,
		"empty elsewhere":      base + "report:\n",
	} {
		if _, err := Parse([]byte(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestParseDuration(t *testing.T) {
	tests := map[string]time.Duration{
		"30s":   30 * time.Second,
		"10m":   10 * time.Minute,
		"2d":    48 * time.Hour,
		"1d12h": 36 * time.Hour,
	}
	for in, want := range tests {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "d", "xd", "2days", "1.5d", "65535d2562047h"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("ParseDuration(%q) should fail", bad)
		}
	}
}

// The report and the app's log replace the file they name, so they must
// never name one that matters.
func TestLoadRefusesToOverwrite(t *testing.T) {
	dir := t.TempDir()
	db := "SQLite format 3\x00 and the data"
	for name, text := range map[string]string{"backup.db": db, "live.db": db, "docker-compose.yml": "services:", "drill.env": "A=1", "old.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"folder", "replica/ltx"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	local := "path: backup.db"
	// On Windows this needs a path such as /C:/dir.
	replica := "litestream: {url: \"" + (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(dir), "/") + "/replica"}).String() + "\"}"
	for _, tt := range []struct{ name, source, report, logs, want string }{
		{"new files", local, "report.json", "app.log", ""},
		{"an old report", local, "old.json", "", ""},
		{"beside a replica", replica, "replica.json", "", ""},
		{"report over the backup", local, "backup.db", "", "report.path: would overwrite the backup"},
		{"report over the backup, long way round", local, "folder/../backup.db", "", "report.path: would overwrite the backup"},
		{"log over the backup", local, "", "./backup.db", "app.logs: would overwrite the backup"},
		{"report over the config", local, "drill.yml", "", "would overwrite the config file"},
		{"log over the Compose file", local, "", "docker-compose.yml", "would overwrite app.compose_file"},
		{"log over the variables", local, "", "drill.env", "would overwrite app.env_file"},
		{"log over the report", local, "out", "out", "must not be the same file"},
		{"log over the default report", local, "", "recoverproof-report.json", "must not be the same file"},
		{"report over another database", local, "live.db", "", "would overwrite a SQLite database"},
		{"log over a folder", local, "", "folder", "is a folder"},
		{"report in the replica", replica, "replica/ltx/report.json", "", "inside the Litestream replica"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && tt.source == replica {
				t.Skip("Litestream does not run on Windows")
			}
			p := filepath.Join(dir, "drill.yml")
			text := "drill: d\nsource: {type: sqlite, " + tt.source + "}\nreport: {path: \"" + tt.report + "\"}\n" +
				"app:\n  compose_file: docker-compose.yml\n  services: [web]\n  env_file: drill.env\n  logs: \"" + tt.logs + "\"\n" +
				"  database: /data/app.db\n  pages: [{name: h, service: web, port: 80, path: /}]\n"
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(p)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("through a link", func(t *testing.T) {
		if err := os.Symlink(filepath.Join(dir, "backup.db"), filepath.Join(dir, "link.db")); err != nil {
			t.Skip(err)
		}
		p := filepath.Join(dir, "drill.yml")
		if err := os.WriteFile(p, []byte("drill: d\nsource: {type: sqlite, path: link.db}\nreport: {path: backup.db}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "would overwrite the backup") {
			t.Errorf("got %v", err)
		}
	})
}
