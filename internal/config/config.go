// Package config loads and validates a drill config file.
//
// Decoding is strict: unknown keys are an error, and keys that belong to
// features not built yet are rejected with a clear message rather than being
// silently ignored. A config that would let a drill pass without checking
// anything is rejected.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Config is a whole drill config.
type Config struct {
	Drill   string   `yaml:"drill"`
	Source  Source   `yaml:"source"`
	Checks  Checks   `yaml:"checks"`
	Timeout Duration `yaml:"timeout"`
	Report  Report   `yaml:"report"`
}

// Source says where the backup comes from.
type Source struct {
	// Type is the kind of backup. Only "sqlite" is supported in this version.
	Type string `yaml:"type"`
	// Path is the backup file. A relative path is resolved against the
	// directory that holds the config file.
	Path string `yaml:"path"`
}

// Checks lists what to verify on the restored copy.
type Checks struct {
	// Integrity runs PRAGMA integrity_check. On unless set to false.
	Integrity *bool `yaml:"integrity"`
	// ForeignKeys runs PRAGMA foreign_key_check.
	ForeignKeys bool `yaml:"foreign_keys"`
	// MinRows maps a table name to the fewest rows it must have.
	MinRows map[string]int64 `yaml:"min_rows"`
	// Freshness checks that the newest data is recent enough (the RPO).
	Freshness *Freshness `yaml:"freshness"`
	// SQL holds custom assertions.
	SQL []Assertion `yaml:"sql"`
	// RestoreTimeTarget is the RTO: the longest the restore may take.
	RestoreTimeTarget Duration `yaml:"restore_time_target"`
}

// Freshness checks the newest timestamp in the data.
type Freshness struct {
	// Query must return one value: a timestamp of the newest data.
	Query string `yaml:"query"`
	// MaxAge is how old that timestamp may be.
	MaxAge Duration `yaml:"max_age"`
}

// Assertion is a custom SQL check that must return exactly one value.
type Assertion struct {
	Name   string `yaml:"name"`
	Query  string `yaml:"query"`
	Expect Scalar `yaml:"expect"`
}

// Report controls where the evidence report is written.
type Report struct {
	Path string `yaml:"path"`
}

const (
	defaultTimeout    = 30 * time.Minute
	defaultReportPath = "recoverproof-report.json"
)

// IntegrityEnabled reports whether the integrity check runs.
func (c Checks) IntegrityEnabled() bool { return c.Integrity == nil || *c.Integrity }

// Count returns how many checks the config asks for.
func (c Checks) Count() int {
	n := len(c.MinRows) + len(c.SQL)
	if c.IntegrityEnabled() {
		n++
	}
	if c.ForeignKeys {
		n++
	}
	if c.Freshness != nil {
		n++
	}
	return n
}

// notYet lists keys from the planned format that this version does not run.
var notYet = map[string]string{
	"app":    "app drills (starting your app against the restored data) are planned for v0.2",
	"notify": "notifications are planned for a later v0.1 release",
}

var drillName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Load reads, decodes and validates the config at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the path is the user's own config file.
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}
	cfg.resolvePaths(filepath.Dir(path))
	return cfg, nil
}

// Parse decodes and validates config data. Relative paths are left as they are.
func Parse(data []byte) (*Config, error) {
	var top map[string]yaml.Node
	if err := yaml.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	for key, why := range notYet {
		if _, ok := top[key]; ok {
			return nil, fmt.Errorf("config: %q is not supported yet: %s", key, why)
		}
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = Duration(defaultTimeout)
	}
	if cfg.Report.Path == "" {
		cfg.Report.Path = defaultReportPath
	}
	return &cfg, nil
}

func (c *Config) validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !drillName.MatchString(c.Drill) {
		add("drill: must be 1-63 characters of a-z, 0-9, '.', '_' or '-', starting with a letter or digit")
	}

	switch c.Source.Type {
	case "sqlite":
	case "":
		add("source.type: required (supported: sqlite)")
	case "litestream", "postgres", "mysql", "restic":
		add("source.type: %q is not supported yet (supported: sqlite)", c.Source.Type)
	default:
		add("source.type: unknown type %q (supported: sqlite)", c.Source.Type)
	}
	if strings.TrimSpace(c.Source.Path) == "" {
		add("source.path: required")
	}
	if strings.Contains(c.Source.Path, "://") {
		add("source.path: remote sources are not supported yet; give a local file path")
	}

	ch := c.Checks
	for table, n := range ch.MinRows {
		if strings.TrimSpace(table) == "" {
			add("checks.min_rows: table name must not be empty")
		}
		if n < 0 {
			add("checks.min_rows.%s: must be 0 or more", table)
		}
	}
	if f := ch.Freshness; f != nil {
		if strings.TrimSpace(f.Query) == "" {
			add("checks.freshness.query: required")
		}
		if f.MaxAge <= 0 {
			add("checks.freshness.max_age: required and must be more than 0 (for example 24h or 2d)")
		}
	}
	seen := map[string]bool{}
	for i, a := range ch.SQL {
		where := fmt.Sprintf("checks.sql[%d]", i)
		if strings.TrimSpace(a.Name) == "" {
			add("%s.name: required", where)
		} else if seen[a.Name] {
			add("%s.name: %q is used twice", where, a.Name)
		}
		seen[a.Name] = true
		if strings.TrimSpace(a.Query) == "" {
			add("%s.query: required", where)
		}
		if !a.Expect.Set {
			add("%s.expect: required", where)
		}
	}
	if ch.RestoreTimeTarget < 0 {
		add("checks.restore_time_target: must not be negative")
	}
	if ch.Count() == 0 {
		add("checks: no checks enabled; a drill must check something")
	}
	if c.Timeout < 0 {
		add("timeout: must not be negative")
	}
	return errors.Join(errs...)
}

func (c *Config) resolvePaths(base string) {
	if !filepath.IsAbs(c.Source.Path) {
		c.Source.Path = filepath.Join(base, c.Source.Path)
	}
	if !filepath.IsAbs(c.Report.Path) {
		c.Report.Path = filepath.Join(base, c.Report.Path)
	}
}

// Duration is a time.Duration that also accepts a "d" (day) suffix, such as
// "2d" or "1d12h".
type Duration time.Duration

// UnmarshalYAML parses a duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return fmt.Errorf("line %d: duration must be text such as 30m or 2d", n.Line)
	}
	v, err := ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// String returns the duration in Go's format.
func (d Duration) String() string { return time.Duration(d).String() }

// ParseDuration is time.ParseDuration plus a leading whole number of days.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	var days time.Duration
	if i := strings.IndexByte(s, 'd'); i > 0 {
		n, err := strconv.ParseUint(s[:i], 10, 16)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		days = time.Duration(n) * 24 * time.Hour
		s = s[i+1:]
		if s == "" {
			return days, nil
		}
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (use units such as 30s, 10m, 24h, 2d)", s)
	}
	return days + v, nil
}

// Scalar is an expected value: a whole number or a piece of text.
type Scalar struct {
	Set    bool
	IsInt  bool
	Int    int64
	String string
}

// UnmarshalYAML accepts a whole number or a string.
func (s *Scalar) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expect must be a single value", n.Line)
	}
	switch n.Tag {
	case "!!int":
		v, err := strconv.ParseInt(n.Value, 0, 64)
		if err != nil {
			return fmt.Errorf("line %d: expect: %w", n.Line, err)
		}
		*s = Scalar{Set: true, IsInt: true, Int: v}
	case "!!str":
		*s = Scalar{Set: true, String: n.Value}
	default:
		return fmt.Errorf("line %d: expect must be a whole number or text (quote it to compare as text)", n.Line)
	}
	return nil
}
