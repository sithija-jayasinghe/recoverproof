package config

import (
	"strings"
	"testing"
)

func TestWholeNumbers(t *testing.T) {
	const base = "drill: x\nsource: {type: sqlite, path: a.db}\n"
	const app = base + "app:\n  compose_file: c.yml\n  services: [web]\n  database: /data/a.db\n  pages:\n    - {name: a, service: web, path: /, "
	settings := []struct{ name, before, after string }{
		{"min_rows", base + "checks: {min_rows: {t: ", "}}\n"},
		{"min_files", base + "files: [{name: f, path: f, min_files: ", "}]\n"},
		{"max_files", base + "files: [{name: f, path: f, min_files: 1, max_files: ", "}]\n"},
		{"port", app + "port: ", "}\n"},
		{"status", app + "port: 80, status: ", "}\n"},
	}
	for _, s := range settings {
		for _, good := range []string{"200", "0xC8", "2_00"} {
			if _, err := Parse([]byte(s.before + good + s.after)); err != nil {
				t.Errorf("%s: %s must be accepted: %v", s.name, good, err)
			}
		}
		for _, bad := range []string{"200.9", "0.9", "200.0", "2e2", ".inf", ".nan"} {
			_, err := Parse([]byte(s.before + bad + s.after))
			if err == nil || !strings.Contains(err.Error(), bad+" must be a whole number") {
				t.Errorf("%s: %s must be refused, got %v", s.name, bad, err)
			}
		}
		for _, bad := range []string{"many", "'200'", "[1]", "99999999999999999999"} {
			if _, err := Parse([]byte(s.before + bad + s.after)); err == nil {
				t.Errorf("%s: %s must be refused", s.name, bad)
			}
		}
	}
	cfg, err := Parse([]byte(base + "checks: {min_rows: {t: 25}}\n"))
	if err != nil || cfg.Checks.MinRows["t"] != 25 {
		t.Fatalf("got %+v, %v", cfg, err)
	}
}
