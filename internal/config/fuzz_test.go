package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzParse checks that no config input crashes the parser, and that a
// config it accepts can never run a drill with no checks (fail closed).
func FuzzParse(f *testing.F) {
	examples, _ := filepath.Glob("../../examples/*.yml")
	for _, path := range examples {
		if data, err := os.ReadFile(path); err == nil { // #nosec G304 -- test reads the repo's own examples.
			f.Add(data)
		}
	}
	f.Add([]byte("drill: x\nsource: {type: sqlite, path: a.db}\nchecks: {integrity: false}\n"))
	f.Add([]byte("drill: x\nsource: {type: sqlite, path: a.db}\nchecks:\n  freshness: {query: q, max_age: 65535d2562047h}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := Parse(data)
		if err != nil {
			return
		}
		if cfg.Checks.Count() == 0 {
			t.Fatalf("accepted a config with no checks:\n%s", data)
		}
		if cfg.Timeout <= 0 || cfg.Checks.RestoreTimeTarget < 0 {
			t.Fatalf("accepted a negative duration:\n%s", data)
		}
		if f := cfg.Checks.Freshness; f != nil && f.MaxAge <= 0 {
			t.Fatalf("accepted max_age %v:\n%s", f.MaxAge, data)
		}
		if cfg.Report.Path == "" {
			t.Fatalf("accepted a config with no report path:\n%s", data)
		}
	})
}

// FuzzParseSize checks that an accepted size is always positive.
func FuzzParseSize(f *testing.F) {
	for _, s := range []string{"10GiB", "500MB", "1B", "9223372036854775807TiB", " 7 kb "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if n, err := ParseSize(s); err == nil && n <= 0 {
			t.Fatalf("ParseSize(%q) = %d", s, n)
		}
	})
}

// FuzzParseDuration checks that a duration written without a minus sign
// never comes out negative (for example by overflowing).
func FuzzParseDuration(f *testing.F) {
	for _, s := range []string{"2d", "1d12h", "30m", "65535d", "65535d2562047h", "-5m"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, err := ParseDuration(s)
		if err == nil && d < 0 && !strings.Contains(s, "-") {
			t.Fatalf("ParseDuration(%q) = %v", s, d)
		}
	})
}
