package config

import (
	"os"
	"path/filepath"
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

func TestParseRejects(t *testing.T) {
	base := "drill: d\nsource: {type: sqlite, path: x.db}\n"
	tests := []struct {
		name, yaml, wantErr string
	}{
		{"unknown key", base + "checks: {integrity: true}\nextra: 1\n", "field extra not found"},
		{"unknown nested key", base + "checks: {integrty: true}\n", "field integrty not found"},
		{"app not built yet", base + "app: {services: [web]}\n", `"app" is not supported yet`},
		{"notify not built yet", base + "notify: {slack_webhook_env: X}\n", `"notify" is not supported yet`},
		{"litestream not built yet", "drill: d\nsource: {type: litestream, path: x}\n", `"litestream" is not supported yet`},
		{"unknown source type", "drill: d\nsource: {type: oracle, path: x}\n", "unknown type"},
		{"remote path", "drill: d\nsource: {type: sqlite, path: 's3://b/x.db'}\n", "remote sources are not supported"},
		{"missing path", "drill: d\nsource: {type: sqlite}\n", "source.path: required"},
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
	for _, bad := range []string{"", "d", "xd", "2days", "1.5d"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("ParseDuration(%q) should fail", bad)
		}
	}
}
