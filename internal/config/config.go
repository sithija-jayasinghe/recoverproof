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
	"io"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sithija-jayasinghe/recoverproof/internal/appdrill"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// Config is a whole drill config.
type Config struct {
	Drill   string   `yaml:"drill"`
	Source  Source   `yaml:"source"`
	Checks  Checks   `yaml:"checks"`
	Timeout Duration `yaml:"timeout"`
	Report  Report   `yaml:"report"`
	Notify  *Notify  `yaml:"notify"`
	App     *App     `yaml:"app"`
	Files   []Files  `yaml:"files"`
}

// Files is a backup of the files that belong to the database, such as
// uploads: a folder or an archive, here or in S3-compatible storage.
type Files struct {
	// Name is for the report.
	Name string `yaml:"name"`
	// Path is a folder, or a .tar, .tar.gz or .zip file.
	Path string `yaml:"path"`
	// S3 is an archive in S3-compatible storage.
	S3 *S3Source `yaml:"s3"`
	// RestoreTo is where the app expects the files, as SERVICE:/path.
	RestoreTo string `yaml:"restore_to"`
	// MinFiles is the fewest files there must be.
	MinFiles Whole `yaml:"min_files"`
	// ListedBy is a query for the files that the database knows about: a
	// path and, if there is a second column, a size or SHA-256.
	ListedBy string `yaml:"listed_by"`
	// MaxSize is the most that an archive, and all files together, may
	// hold. MaxFiles is how many files and folders there may be.
	MaxSize  Size  `yaml:"max_size"`
	MaxFiles Whole `yaml:"max_files"`
}

// Location is the backup's address for reports.
func (f Files) Location() string {
	if f.S3 != nil {
		return f.S3.Location()
	}
	return f.Path
}

// App starts the user's app on the restored data and checks that it works.
type App struct {
	// ComposeFile is the app's Docker Compose file. It is read, never run.
	ComposeFile string `yaml:"compose_file"`
	// Services are the services to start.
	Services []string `yaml:"services"`
	// EnvFile holds made-up values for the drill, in place of the real ones.
	EnvFile string `yaml:"env_file"`
	// Database is where the app expects its database in the container.
	Database string `yaml:"database"`
	// StartEmpty lists mounts the app can do without the data of, as
	// SERVICE:/path.
	StartEmpty []string `yaml:"start_empty"`
	// ReadyWithin is how long the app may take to start.
	ReadyWithin Duration `yaml:"ready_within"`
	// Logs is a file for what the app printed. It can hold personal data, so
	// nothing is kept unless this is set.
	Logs string `yaml:"logs"`
	// Pages are the pages to check.
	Pages []Page `yaml:"pages"`
}

// Page is one page of the app, and what it must be like.
type Page struct {
	Name    string            `yaml:"name"`
	Service string            `yaml:"service"`
	Port    Whole             `yaml:"port"`
	Path    string            `yaml:"path"`
	Headers map[string]string `yaml:"headers"`
	// Status is the expected status code, 200 by default.
	Status   Whole  `yaml:"status"`
	Contains string `yaml:"contains"`
}

// Smoke is the page in the form the drill runs.
func (p Page) Smoke() appdrill.Smoke {
	return appdrill.Smoke{Service: p.Service, Port: int(p.Port), Path: p.Path, Headers: p.Headers, Status: int(p.Status), Contains: p.Contains}
}

// Source says where the backup comes from: a local Path or an S3 object.
type Source struct {
	// Type is the kind of backup. Only "sqlite" is supported in this version.
	Type string `yaml:"type"`
	// Path is a local backup file. A relative path is resolved against the
	// directory that holds the config file.
	Path string `yaml:"path"`
	// S3 is a backup in S3-compatible storage.
	S3 *S3Source `yaml:"s3"`
	// Litestream is a Litestream replica, restored with the litestream
	// program.
	Litestream *LitestreamSource `yaml:"litestream"`
}

// LitestreamSource is a Litestream replica. For s3:// replicas, credentials
// are read from the environment at run time, like the s3 source.
type LitestreamSource struct {
	// URL is the replica: s3://bucket/path or file:///absolute/path.
	URL string `yaml:"url"`
	// Endpoint and Region are for s3:// replicas on S3-compatible storage.
	Endpoint string `yaml:"endpoint"`
	Region   string `yaml:"region"`
	// Binary is the litestream program: a path, or a name found in PATH.
	// Default "litestream".
	Binary string `yaml:"binary"`
	// MaxSize is the largest restored database accepted.
	MaxSize Size `yaml:"max_size"`
}

// IsS3 reports whether the replica is in S3-compatible storage.
func (l LitestreamSource) IsS3() bool { return strings.HasPrefix(l.URL, "s3://") }

// S3Source is a backup object in S3-compatible storage. Credentials are not
// part of the config: they are read from the environment at run time.
type S3Source struct {
	// Endpoint is the service URL, such as
	// https://<account>.r2.cloudflarestorage.com. Empty means AWS S3.
	Endpoint string `yaml:"endpoint"`
	// Region is the bucket's region; "auto" for Cloudflare R2.
	Region string `yaml:"region"`
	Bucket string `yaml:"bucket"`
	// Key is one exact object. Use either Key or Prefix.
	Key string `yaml:"key"`
	// Prefix picks the newest object under it whose name (the part after
	// the prefix) matches Pattern.
	Prefix  string `yaml:"prefix"`
	Pattern string `yaml:"pattern"`
	// PathStyle puts the bucket in the URL path. On by default when an
	// endpoint is set, off for AWS.
	PathStyle *bool `yaml:"path_style"`
	// MaxSize is the largest backup that will be downloaded.
	MaxSize Size `yaml:"max_size"`
}

// PathStyleEnabled reports whether to use path-style URLs.
func (s S3Source) PathStyleEnabled() bool {
	if s.PathStyle != nil {
		return *s.PathStyle
	}
	return s.Endpoint != ""
}

// Location is the backup's address for reports, such as s3://bucket/key.
func (s S3Source) Location() string {
	if s.Key != "" {
		return "s3://" + s.Bucket + "/" + s.Key
	}
	return "s3://" + s.Bucket + "/" + s.Prefix + s.Pattern
}

// Checks lists what to verify on the restored copy.
type Checks struct {
	// Integrity runs PRAGMA integrity_check. On unless set to false.
	Integrity *bool `yaml:"integrity"`
	// ForeignKeys runs PRAGMA foreign_key_check.
	ForeignKeys bool `yaml:"foreign_keys"`
	// MinRows maps a table name to the fewest rows it must have.
	MinRows map[string]Whole `yaml:"min_rows"`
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

// Notify sends the drill result somewhere people will see it. Webhook URLs
// are secrets (a Slack URL is its own password), so the config only names
// the environment variables that hold them.
type Notify struct {
	// On is when to send: "failure" (the default) or "always".
	On string `yaml:"on"`
	// SlackWebhookEnv names the variable holding a Slack incoming webhook URL.
	SlackWebhookEnv string `yaml:"slack_webhook_env"`
	// WebhookURLEnv names the variable holding a URL that receives the full
	// JSON report in a POST request.
	WebhookURLEnv string `yaml:"webhook_url_env"`
}

// Notify "on" values.
const (
	NotifyOnFailure = "failure"
	NotifyOnAlways  = "always"
)

var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

const (
	defaultTimeout    = 30 * time.Minute
	defaultReady      = 2 * time.Minute
	defaultReportPath = "recoverproof-report.json"
	defaultMaxSize    = 10 << 30 // 10 GiB
	defaultMaxFiles   = 1_000_000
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
	if err := cfg.checkOutputs(path); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return cfg, nil
}

// checkOutputs refuses to write the report or the app's log over a file that
// matters. Both replace what is there, so one wrong path would destroy the
// backup that the drill has just tested.
func (c *Config) checkOutputs(configPath string) error {
	inputs := []struct{ what, path string }{{"the config file", configPath}, {"the backup (source.path)", c.Source.Path}}
	for i, f := range c.Files {
		inputs = append(inputs, struct{ what, path string }{fmt.Sprintf("the backup (files[%d].path)", i), f.Path})
	}
	outputs := []struct{ key, path string }{{"report.path", c.Report.Path}}
	if a := c.App; a != nil {
		inputs = append(inputs, struct{ what, path string }{"app.compose_file", a.ComposeFile}, struct{ what, path string }{"app.env_file", a.EnvFile})
		if a.Logs != "" {
			outputs = append(outputs, struct{ key, path string }{"app.logs", a.Logs})
		}
	}
	var errs []error
	for i, out := range outputs {
		for _, in := range inputs {
			if in.path != "" && samePath(out.path, in.path) {
				errs = append(errs, fmt.Errorf("%s: would overwrite %s; choose another file", out.key, in.what))
			}
		}
		if i > 0 && samePath(out.path, outputs[0].path) {
			errs = append(errs, fmt.Errorf("%s: must not be the same file as %s", out.key, outputs[0].key))
		}
		if l := c.Source.Litestream; l != nil && inReplica(out.path, l.URL) {
			errs = append(errs, fmt.Errorf("%s: is inside the Litestream replica; choose another folder", out.key))
		}
		for j, f := range c.Files {
			if fi, err := os.Stat(f.Path); f.Path != "" && err == nil && fi.IsDir() && inFolder(out.path, f.Path) {
				errs = append(errs, fmt.Errorf("%s: is inside a backup (files[%d].path); choose another folder", out.key, j))
			}
		}
		if fi, err := os.Stat(out.path); err == nil && fi.IsDir() {
			errs = append(errs, fmt.Errorf("%s: is a folder; give the name of a file", out.key))
		} else if isDatabase(out.path) {
			errs = append(errs, fmt.Errorf("%s: would overwrite a SQLite database; choose another file", out.key))
		}
	}
	return errors.Join(errs...)
}

// samePath reports whether two paths lead to the same file, also through a
// link or in other capitals.
func samePath(a, b string) bool {
	if absolute(a) == absolute(b) {
		return true
	}
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b) // #nosec G703 -- only looks, at paths from the user's own config.
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

func absolute(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

// inReplica reports whether path is in the folder of a file:// replica.
func inReplica(path, replica string) bool {
	u, err := url.Parse(replica)
	if err != nil || u.Scheme != "file" {
		return false
	}
	return inFolder(path, filepath.FromSlash(u.Path))
}

// inFolder reports whether a file at path would be somewhere in root, also
// through a link.
func inFolder(path, root string) bool {
	start := filepath.Dir(absolute(path))
	if real, err := filepath.EvalSymlinks(start); err == nil {
		start = real
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		if samePath(dir, root) {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// isDatabase reports whether path is an existing SQLite database.
func isDatabase(path string) bool {
	const magic = "SQLite format 3\x00"
	if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path) // #nosec G304 -- the path is from the user's own config.
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(magic))
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == magic
}

// AlertTarget reads just enough of a config that Load refused to report the
// failure: the drill's name and its notify block. Notify is nil when the file
// cannot be read or has no usable notify block. The name is "unknown" when
// the file has no valid one.
func AlertTarget(path string) (drill string, n *Notify) {
	drill = "unknown"
	data, err := os.ReadFile(path) // #nosec G304 -- the path is the user's own config file.
	if err != nil {
		return drill, nil
	}
	var c struct {
		Drill  yaml.Node `yaml:"drill"`
		Notify yaml.Node `yaml:"notify"`
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		return drill, nil
	}
	if drillName.MatchString(c.Drill.Value) {
		drill = c.Drill.Value
	}
	if c.Notify.Decode(&n) != nil || n == nil || len(n.validate()) > 0 {
		return drill, nil
	}
	return drill, n
}

// Parse decodes and validates config data. Relative paths are left as they are.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// The decoder reads one YAML document. Anything after a "---" line would
	// be dropped without a word, and with it the checks it holds.
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New(`config: only one YAML document is allowed; remove the "---" line and what follows it, or merge the two`)
	}
	if err := checkNotEmpty(data); err != nil {
		return nil, err
	}
	if cfg.App != nil {
		if cfg.App.ReadyWithin == 0 {
			cfg.App.ReadyWithin = Duration(defaultReady)
		}
		for i := range cfg.App.Pages {
			if cfg.App.Pages[i].Status == 0 {
				cfg.App.Pages[i].Status = 200
			}
		}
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
	if cfg.Notify != nil && cfg.Notify.On == "" {
		cfg.Notify.On = NotifyOnFailure
	}
	for i := range cfg.Files {
		f := &cfg.Files[i]
		if f.MaxSize == 0 {
			f.MaxSize = defaultMaxSize
		}
		if f.MaxFiles == 0 {
			f.MaxFiles = defaultMaxFiles
		}
		if f.S3 != nil {
			f.S3.MaxSize = f.MaxSize
		}
	}
	if cfg.Source.S3 != nil && cfg.Source.S3.MaxSize == 0 {
		cfg.Source.S3.MaxSize = defaultMaxSize
	}
	if cfg.Source.Litestream != nil && cfg.Source.Litestream.MaxSize == 0 {
		cfg.Source.Litestream.MaxSize = defaultMaxSize
	}
	return &cfg, nil
}

// checkNotEmpty refuses settings with nothing after them in the parts of the
// config that add checks or alerts. The decoder reads "freshness:" on its own
// as no freshness check, so a drill would pass without it.
func checkNotEmpty(data []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	var errs []error
	var walk func(where string, n *yaml.Node)
	walk = func(where string, n *yaml.Node) {
		switch n.Kind {
		case yaml.AliasNode:
			walk(where, n.Alias)
		case yaml.ScalarNode:
			if n.Tag == "!!null" {
				errs = append(errs, fmt.Errorf("config: line %d: %s has no value; fill it in or remove the line", n.Line, where))
			}
		case yaml.SequenceNode:
			for i, c := range n.Content {
				walk(fmt.Sprintf("%s[%d]", where, i), c)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(where+"."+n.Content[i].Value, n.Content[i+1])
			}
		}
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		switch key := root.Content[i].Value; key {
		case "checks", "app", "notify", "files":
			walk(key, root.Content[i+1])
			if n := root.Content[i+1]; key == "files" && n.Kind == yaml.SequenceNode && len(n.Content) == 0 {
				errs = append(errs, fmt.Errorf("config: line %d: files is empty; fill it in or remove the line", n.Line))
			}
		}
	}
	return errors.Join(errs...)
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
	case "litestream":
		add("source.type: use type: sqlite with a source.litestream block")
	case "postgres", "mysql", "restic":
		add("source.type: %q is not supported yet (supported: sqlite)", c.Source.Type)
	default:
		add("source.type: unknown type %q (supported: sqlite)", c.Source.Type)
	}
	hasPath := strings.TrimSpace(c.Source.Path) != ""
	set := 0
	for _, b := range []bool{hasPath, c.Source.S3 != nil, c.Source.Litestream != nil} {
		if b {
			set++
		}
	}
	switch {
	case set > 1:
		add("source: set only one of path, s3 or litestream")
	case set == 0:
		add("source: set path (a local file), s3 (an object in S3-compatible storage) or litestream (a Litestream replica)")
	case hasPath && strings.Contains(c.Source.Path, "://"):
		add("source.path: must be a local file path; for S3 use the source.s3 block")
	case c.Source.S3 != nil:
		errs = append(errs, c.Source.S3.validate("source.s3")...)
	case c.Source.Litestream != nil:
		errs = append(errs, c.Source.Litestream.validate()...)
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
	if c.Notify != nil {
		errs = append(errs, c.Notify.validate()...)
	}
	if c.App != nil {
		errs = append(errs, c.App.validate()...)
	}
	names := map[string]bool{}
	for i, f := range c.Files {
		errs = append(errs, f.validate(fmt.Sprintf("files[%d]", i), c.App)...)
		if names[f.Name] {
			add("files[%d].name: %q is used twice", i, f.Name)
		}
		names[f.Name] = true
	}
	return errors.Join(errs...)
}

// validate checks f, which is at where in the config.
func (f *Files) validate(where string, app *App) []error {
	var errs []error
	add := func(format string, v ...any) { errs = append(errs, fmt.Errorf(where+format, v...)) }
	if !drillName.MatchString(f.Name) {
		add(".name: must be 1-63 characters of a-z, 0-9, '.', '_' or '-', starting with a letter or digit")
	}
	hasPath := strings.TrimSpace(f.Path) != ""
	switch {
	case hasPath == (f.S3 != nil):
		add(": set either path (a folder or an archive) or s3 (an archive in S3-compatible storage)")
	case strings.Contains(f.Path, "://"):
		add(".path: must be a local path; for S3 use the s3 block")
	case f.S3 != nil:
		errs = append(errs, f.S3.validate(where+".s3")...)
		if f.S3.MaxSize != 0 {
			add(".s3.max_size: use %s.max_size instead; it also limits what is in the archive", where)
		}
	}
	service, target, _ := strings.Cut(f.RestoreTo, ":")
	switch {
	case app == nil && f.RestoreTo != "":
		add(".restore_to: is only for a drill with an app")
	case app != nil && (!slices.Contains(app.Services, service) || !strings.HasPrefix(target, "/")):
		// Without the files the app would start, and most pages would work.
		add(".restore_to: say where the app expects the files, as SERVICE:/path with one of app.services")
	}
	if strings.TrimSpace(f.ListedBy) == "" && f.MinFiles <= 0 {
		add(": set listed_by (a query for the files that the database knows about), min_files, or both")
	}
	if f.MinFiles < 0 {
		add(".min_files: must not be negative")
	}
	if f.MaxSize < 0 {
		add(".max_size: must be more than 0")
	}
	if f.MaxFiles < 0 {
		add(".max_files: must be more than 0")
	}
	return errs
}

func (c *Config) resolvePaths(base string) {
	if c.Source.Path != "" && !filepath.IsAbs(c.Source.Path) {
		c.Source.Path = filepath.Join(base, c.Source.Path)
	}
	for i := range c.Files {
		if f := &c.Files[i]; f.Path != "" && !filepath.IsAbs(f.Path) {
			f.Path = filepath.Join(base, f.Path)
		}
	}
	if !filepath.IsAbs(c.Report.Path) {
		c.Report.Path = filepath.Join(base, c.Report.Path)
	}
	if a := c.App; a != nil {
		if !filepath.IsAbs(a.ComposeFile) {
			a.ComposeFile = filepath.Join(base, a.ComposeFile)
		}
		if a.Logs != "" && !filepath.IsAbs(a.Logs) {
			a.Logs = filepath.Join(base, a.Logs)
		}
		if a.EnvFile != "" && !filepath.IsAbs(a.EnvFile) {
			a.EnvFile = filepath.Join(base, a.EnvFile)
		}
	}
}

func (a *App) validate() []error {
	var errs []error
	add := func(format string, v ...any) { errs = append(errs, fmt.Errorf(format, v...)) }
	if a.ComposeFile == "" {
		add("app.compose_file: required")
	}
	if len(a.Services) == 0 {
		add("app.services: list the services to start")
	}
	if !strings.HasPrefix(a.Database, "/") {
		add("app.database: where the app expects its database in the container, such as /app/data/app.db")
	}
	if a.ReadyWithin < 0 {
		add("app.ready_within: must not be negative")
	}
	// An app that starts and is never looked at proves little.
	if len(a.Pages) == 0 {
		add("app.pages: list at least one page to check")
	}
	seen := map[string]bool{}
	for i, p := range a.Pages {
		if p.Name == "" {
			add("app.pages[%d]: needs a name for the report", i)
		} else if seen[p.Name] {
			add("app.pages[%d]: the name is used twice", i)
		}
		seen[p.Name] = true
		if !slices.Contains(a.Services, p.Service) {
			add("app.pages[%d]: service must be one of app.services", i)
		} else if _, err := p.Smoke().URL(); err != nil {
			add("app.pages[%d]: %w", i, err)
		}
	}
	return errs
}

func (n *Notify) validate() []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	switch n.On {
	case "", NotifyOnFailure, NotifyOnAlways:
	default:
		add("notify.on: must be failure or always")
	}
	if n.SlackWebhookEnv == "" && n.WebhookURLEnv == "" {
		add("notify: set slack_webhook_env or webhook_url_env (or remove notify)")
	}
	for key, v := range map[string]string{"slack_webhook_env": n.SlackWebhookEnv, "webhook_url_env": n.WebhookURLEnv} {
		if v == "" {
			continue
		}
		if strings.Contains(v, "://") {
			add("notify.%s: give the name of an environment variable that holds the URL, not the URL itself (webhook URLs are secrets)", key)
		} else if !envName.MatchString(v) {
			add("notify.%s: must be an environment variable name such as RECOVERPROOF_SLACK_WEBHOOK", key)
		}
	}
	return errs
}

func (l *LitestreamSource) validate() []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	u, err := url.Parse(l.URL)
	switch {
	case l.URL == "":
		add("source.litestream.url: required (s3://bucket/path or file:///absolute/path)")
	case err != nil:
		add("source.litestream.url: invalid URL")
	case u.Scheme == "s3":
		if u.Host == "" {
			add("source.litestream.url: give the bucket, as in s3://bucket/path")
		}
		if strings.TrimSpace(l.Region) == "" {
			add("source.litestream.region: required for s3:// replicas (for Cloudflare R2 use auto)")
		}
		if l.Endpoint != "" {
			if e, err := url.Parse(l.Endpoint); err != nil {
				add("source.litestream.endpoint: invalid URL")
			} else if err := s3.CheckEndpoint(e); err != nil {
				add("source.litestream.endpoint: %s", strings.TrimPrefix(err.Error(), "s3: "))
			}
		}
	case u.Scheme == "file":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			add("source.litestream.url: a file replica needs an absolute path, as in file:///var/backups/app")
		}
		if l.Endpoint != "" || l.Region != "" {
			add("source.litestream: endpoint and region are only for s3:// replicas")
		}
	default:
		add("source.litestream.url: %q replicas are not supported yet (supported: s3://, file://)", u.Scheme)
	}
	if u != nil && u.User != nil {
		add("source.litestream.url: must not contain credentials; they are read from the environment")
	}
	// Litestream takes settings from these, an endpoint with plain http among
	// them, and nothing here would have checked it. For a file replica it
	// drops what follows the "?", which leaves another folder.
	if u != nil && (u.RawQuery != "" || u.ForceQuery) {
		add(`source.litestream.url: must not have a "?"; use the endpoint and region settings, or write %%3F if it is part of a name`)
	}
	if u != nil && u.Scheme == "s3" && strings.Contains(u.Host, ":") {
		add("source.litestream.url: must not have a port; give the bucket here and the address in endpoint")
	}
	return errs
}

// validate checks s, which is at where in the config.
func (s *S3Source) validate(where string) []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(where+format, a...)) }
	if s.Endpoint != "" {
		u, err := url.Parse(s.Endpoint)
		if err != nil {
			add(".endpoint: invalid URL")
		} else if err := s3.CheckEndpoint(u); err != nil {
			add(".endpoint: %s", strings.TrimPrefix(err.Error(), "s3: "))
		}
	}
	if strings.TrimSpace(s.Region) == "" {
		add(".region: required (for Cloudflare R2 use auto)")
	}
	if strings.TrimSpace(s.Bucket) == "" {
		add(".bucket: required")
	}
	switch {
	case s.Key != "" && s.Prefix != "":
		add(": set either key or prefix, not both")
	case s.Key == "" && s.Prefix == "":
		add(": set key (one object) or prefix with pattern (the newest matching object)")
	case s.Key != "":
		if strings.HasSuffix(s.Key, "/") {
			add(".key: must name an object, not a folder (use prefix and pattern for the newest object in a folder)")
		}
		if s.Pattern != "" {
			add(".pattern: only used with prefix")
		}
	default:
		if s.Pattern == "" {
			add(".pattern: required with prefix, so that only backup files can be picked (for example *.db)")
		} else if _, err := path.Match(s.Pattern, ""); err != nil {
			add(".pattern: invalid pattern")
		}
	}
	if s.MaxSize < 0 {
		add(".max_size: must be more than 0")
	}
	return errs
}

// Whole is a whole number. The YAML decoder drops the decimals of a number
// such as 1.9, which would make a check weaker than what was written.
type Whole int64

// UnmarshalYAML refuses a number with decimals or an exponent.
func (w *Whole) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!float" {
		return fmt.Errorf("line %d: %s must be a whole number", n.Line, n.Value)
	}
	var v int64
	if err := n.Decode(&v); err != nil {
		return err
	}
	*w = Whole(v)
	return nil
}

// Size is a number of bytes. It accepts a plain number or a number with a
// unit: B, KB, MB, GB, TB (powers of 1000) or KiB, MiB, GiB, TiB (powers of
// 1024).
type Size int64

// UnmarshalYAML parses a size.
func (z *Size) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseSize(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*z = Size(v)
	return nil
}

var sizeUnits = map[string]int64{
	"": 1, "B": 1,
	"KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
	"KIB": 1 << 10, "MIB": 1 << 20, "GIB": 1 << 30, "TIB": 1 << 40,
}

// ParseSize parses a size such as 500MB or 10GiB.
func ParseSize(s string) (int64, error) {
	t := strings.TrimSpace(s)
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	unit, ok := sizeUnits[strings.ToUpper(strings.TrimSpace(t[i:]))]
	if i == 0 || !ok {
		return 0, fmt.Errorf("invalid size %q (use a number with B, KB, MB, GB, TB, KiB, MiB, GiB or TiB)", s)
	}
	n, err := strconv.ParseInt(t[:i], 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/unit {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n * unit, nil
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
	if v > 0 && days > math.MaxInt64-v {
		return 0, fmt.Errorf("invalid duration %q: too long", s)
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
