package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// App is what a drill starts.
type App struct {
	// Services are in the order to start them.
	Services []Service
	// DatabaseVolume is the volume that gets the restored database, and
	// DatabasePath is where in it the app expects the file.
	DatabaseVolume string
	DatabasePath   string
	// EmptyVolumes start with nothing in them, because the user said so.
	EmptyVolumes []string
	// Restores says where the files of each entry in Options.Restore go.
	Restores []Restore
	// Live are the folders of this machine that the app itself uses. The
	// drill never does.
	Live []string
}

// Restore is a place for restored files.
type Restore struct {
	Volume string
	// Path is a folder in the volume, or "" for all of it.
	Path string
	// Hidden are folders under Path where the service has another mount, so
	// that it would not see files that are restored there.
	Hidden []string
}

// Service is one container of the app.
type Service struct {
	Name  string
	Image string
	// Entrypoint and Command replace the image's own when they are not nil.
	Entrypoint []string
	Command    []string
	Env        map[string]string
	User       string
	WorkDir    string
	Init       bool
	ReadOnly   bool
	// Tmpfs are paths kept in memory, with docker's options, if any.
	Tmpfs  []string
	Mounts []Mount
	// Aliases are other names the app may know this service by.
	Aliases   []string
	DependsOn []Dependency
	Health    *Health
}

// Mount puts one of the drill's volumes at Target.
type Mount struct {
	Volume   string
	Target   string
	ReadOnly bool
	// NoCopy is for a folder of the machine: it hides what the image has at
	// Target. Docker copies that into an empty volume.
	NoCopy bool
}

// Dependency is a service that has to be ready first.
type Dependency struct {
	Service string
	// Condition is service_started, service_healthy or
	// service_completed_successfully.
	Condition string
}

// Health is how to tell that a service works. Test is in Docker's form,
// starting with CMD or CMD-SHELL.
type Health struct {
	Disabled                                      bool
	Test                                          []string
	Interval, Timeout, StartPeriod, StartInterval time.Duration
	Retries                                       int
}

// Options say what the drill knows and the Compose file does not.
type Options struct {
	// Services are the ones to start.
	Services []string
	// Env holds the drill's variables, from ParseEnv.
	Env map[string]string
	// Database is where the app expects its database, as an absolute path in
	// the container.
	Database string
	// StartEmpty lists mounts whose data the app can do without, such as a
	// cache, as SERVICE:/path.
	StartEmpty []string
	// Restore lists where files are restored to, as SERVICE:/path.
	Restore []string
}

// Normalizer runs "docker compose config" on a file and returns the JSON.
type Normalizer interface {
	ComposeConfig(ctx context.Context, folder string, file []byte, env map[string]string) ([]byte, error)
}

// maxFile is far more than any Compose file needs.
const maxFile = 1 << 20

// Load reads the app from the Compose file at name.
func Load(ctx context.Context, n Normalizer, name string, opt Options) (*App, error) {
	fi, err := os.Stat(name)
	if err != nil {
		return nil, errors.New("cannot read the Compose file (app.compose_file)")
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxFile {
		return nil, errors.New("app.compose_file is not a Compose file")
	}
	data, err := os.ReadFile(name) // #nosec G304 -- the path is from the user's own config.
	if err != nil {
		return nil, errors.New("cannot read the Compose file (app.compose_file)")
	}
	small, err := Reduce(data, opt.Services, opt.Env)
	if err != nil {
		return nil, err
	}
	folder, err := filepath.Abs(filepath.Dir(name))
	if err != nil {
		return nil, errors.New("cannot find the folder of the Compose file (app.compose_file)")
	}
	out, err := n.ComposeConfig(ctx, folder, small.YAML, forDocker(opt.Env))
	if err != nil {
		return nil, err
	}
	return Read(out, small.UsesEnvFile, opt)
}

// The JSON that docker compose config prints, as far as Reduce lets fields
// through. Anything else in it is an error.
type (
	project struct {
		Name     string
		Networks json.RawMessage
		Volumes  json.RawMessage
		Services map[string]service
	}
	service struct {
		Image         string
		ContainerName string `json:"container_name"`
		Entrypoint    []string
		Command       []string
		Environment   map[string]*string
		User          string
		WorkingDir    string `json:"working_dir"`
		Init          bool
		ReadOnly      bool `json:"read_only"`
		Tmpfs         []string
		Volumes       []volume
		DependsOn     map[string]dependsOn `json:"depends_on"`
		Healthcheck   *healthcheck
		// Compose adds the default network by itself.
		Networks json.RawMessage
	}
	volume struct {
		Type, Source, Target string
		ReadOnly             bool `json:"read_only"`
		Consistency          string
		Bind                 json.RawMessage
		Volume               struct {
			NoCopy  bool
			Subpath string
		}
		Tmpfs json.RawMessage
	}
	dependsOn struct {
		Condition         string
		Required, Restart bool
	}
	healthcheck struct {
		Disable       bool
		Test          []string
		Interval      string
		Timeout       string
		StartPeriod   string `json:"start_period"`
		StartInterval string `json:"start_interval"`
		Retries       int
	}
)

// Read turns the output of docker compose config into an App.
func Read(data []byte, usesEnvFile []string, opt Options) (*App, error) {
	// Compose doubles every dollar sign, so that its output can be read back
	// as a Compose file. One on its own means it did not.
	if bytes.Contains(bytes.ReplaceAll(data, []byte("$$"), nil), []byte("$")) {
		return nil, errors.New("docker compose described the app in a way Recoverproof does not know")
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.ReplaceAll(data, []byte("$$"), []byte("$"))))
	dec.DisallowUnknownFields()
	var p project
	if err := dec.Decode(&p); err != nil {
		return nil, errors.New("docker compose described the app in a way Recoverproof does not know")
	}
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !cleanPath(opt.Database) {
		return nil, errors.New("app.database must be an absolute path in the container, such as /app/data/app.db")
	}

	app := &App{}
	byName := map[string]Service{}
	for _, name := range opt.Services {
		in, ok := p.Services[name]
		if !ok || in.Image == "" {
			add("service %s: docker compose left it out", clip(name))
			continue
		}
		s := Service{
			Name: name, Image: in.Image, Entrypoint: in.Entrypoint, Command: in.Command,
			User: in.User, WorkDir: in.WorkingDir, Init: in.Init, ReadOnly: in.ReadOnly, Tmpfs: in.Tmpfs,
			Env: map[string]string{},
		}
		if in.ContainerName != "" && in.ContainerName != name {
			s.Aliases = []string{in.ContainerName}
		}
		if slices.Contains(usesEnvFile, name) {
			for k, v := range opt.Env {
				s.Env[k] = v
			}
		}
		for _, k := range sortedKeys(in.Environment) {
			if v := in.Environment[k]; v != nil {
				s.Env[k] = *v
			} else if v, ok := opt.Env[k]; ok {
				// Compose was not told about it: see forDocker.
				s.Env[k] = v
			} else {
				add("service %s: needs the variable %s, which is not in app.env_file", name, clip(k))
			}
		}
		for _, dep := range sortedKeys(in.DependsOn) {
			d := Dependency{dep, in.DependsOn[dep].Condition}
			switch d.Condition {
			case "service_started", "service_healthy", "service_completed_successfully":
				s.DependsOn = append(s.DependsOn, d)
			default:
				add("service %s: depends_on.%s has an unknown condition", name, clip(dep))
			}
		}
		if in.Healthcheck != nil {
			h, err := in.Healthcheck.read()
			if err != nil {
				add("service %s: %w", name, err)
			}
			s.Health = h
		}
		byName[name] = s
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if err := app.mount(p.Services, byName, opt); err != nil {
		return nil, err
	}
	return app, app.order(byName, opt.Services)
}

func (h *healthcheck) read() (*Health, error) {
	out := &Health{Disabled: h.Disable, Test: h.Test, Retries: h.Retries}
	if len(h.Test) > 0 && h.Test[0] == "NONE" {
		out.Disabled = true
	}
	if !out.Disabled && len(h.Test) > 0 && (len(h.Test) < 2 || h.Test[0] != "CMD" && h.Test[0] != "CMD-SHELL") {
		return nil, errors.New("healthcheck.test is not usable")
	}
	for _, d := range []struct {
		name, text string
		to         *time.Duration
	}{
		{"interval", h.Interval, &out.Interval},
		{"timeout", h.Timeout, &out.Timeout},
		{"start_period", h.StartPeriod, &out.StartPeriod},
		{"start_interval", h.StartInterval, &out.StartInterval},
	} {
		if d.text == "" {
			continue
		}
		v, err := time.ParseDuration(d.text)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("healthcheck.%s is not a duration", d.name)
		}
		*d.to = v
	}
	return out, nil
}

// mount decides what goes at each of the app's mounts. The user's own
// folders and volumes are never used: a mount is the one with the database,
// one that files are restored to, one the user said can start empty, or a
// reason to refuse the app.
func (a *App) mount(in map[string]service, byName map[string]Service, opt Options) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	// The same volume can be mounted in several services, at different
	// paths. id tells whether two mounts are the same one.
	id := func(name string, v volume) string {
		if v.Source == "" {
			return "unnamed\x00" + name + "\x00" + v.Target
		}
		return v.Type + "\x00" + v.Source
	}
	database := map[string]string{} // id to the path of the database in it
	for _, name := range opt.Services {
		var holds *volume
		for _, v := range in[name].Volumes {
			target := path.Clean(v.Target)
			if (target == opt.Database || strings.HasPrefix(opt.Database, target+"/")) &&
				(holds == nil || len(target) > len(path.Clean(holds.Target))) {
				holds = &v
			}
		}
		if holds == nil {
			continue
		}
		for _, t := range in[name].Tmpfs {
			where, _, _ := strings.Cut(t, ":")
			if where = path.Clean(where); len(where) >= len(path.Clean(holds.Target)) && (where == opt.Database || strings.HasPrefix(opt.Database, where+"/")) {
				add("service %s: the tmpfs at %s hides app.database, so the app would not see the restored copy", name, clip(where))
			}
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(opt.Database, path.Clean(holds.Target)), "/")
		switch {
		case rel == "":
			add("service %s: mounts the database file by itself; mount its folder instead, because SQLite keeps more files beside it", name)
		case holds.Type != "volume" && holds.Type != "bind":
			add("service %s: app.database is on a mount that cannot hold it", name)
		default:
			database[id(name, *holds)] = rel
		}
	}
	if len(errs) == 0 && len(database) == 0 {
		add("no mount of the chosen services holds app.database (%s), so the app would not see the restored copy", clip(opt.Database))
	}
	if len(database) > 1 {
		add("app.database (%s) is a different mount in different services", clip(opt.Database))
	}

	restored := map[string]bool{} // by id
	restoreIDs := []string{}      // for each entry in opt.Restore
	restores := []Restore{}       // the same, still without the volume
	for _, to := range opt.Restore {
		service, target, _ := strings.Cut(to, ":")
		if !slices.Contains(opt.Services, service) || !cleanPath(target) {
			add("restore_to: %s is not a place in one of the chosen services (write it as SERVICE:/path)", clip(to))
			continue
		}
		v, hidden := place(in[service], target)
		if v == nil {
			add("restore_to: %s is not on a volume or folder that is mounted there, so the app would lose the files", clip(to))
			continue
		}
		key := id(service, *v)
		restored[key] = true
		restoreIDs = append(restoreIDs, key)
		restores = append(restores, Restore{Path: strings.TrimPrefix(strings.TrimPrefix(target, path.Clean(v.Target)), "/"), Hidden: hidden})
	}

	emptyUsed := map[string]bool{}
	names := map[string]string{} // id to the drill's name for the volume
	volumeFor := func(key string) string {
		if names[key] == "" {
			names[key] = fmt.Sprintf("data%d", len(names))
		}
		return names[key]
	}
	for _, name := range opt.Services {
		s := byName[name]
		for _, v := range in[name].Volumes {
			target := path.Clean(v.Target)
			key := id(name, v)
			rel, isDatabase := database[key]
			wanted := slices.Contains(opt.StartEmpty, name+":"+target)
			emptyUsed[name+":"+target] = true
			noCopy := v.Type == "bind" || v.Volume.NoCopy
			if v.Type == "bind" && !slices.Contains(a.Live, v.Source) {
				a.Live = append(a.Live, v.Source)
			}
			switch {
			case !cleanPath(target):
				add("service %s: a mount has no usable path in the container", name)
			case v.Volume.Subpath != "":
				add("service %s: the mount at %s uses part of a volume, which is not supported", name, clip(target))
			case isDatabase && wanted:
				add("service %s: %s holds the database, so it cannot start empty", name, clip(target))
			case isDatabase:
				a.DatabaseVolume, a.DatabasePath = volumeFor(key), rel
				s.Mounts = append(s.Mounts, Mount{a.DatabaseVolume, target, v.ReadOnly, noCopy})
			case v.Type == "tmpfs":
				s.Tmpfs = append(s.Tmpfs, target)
			case restored[key] && wanted:
				add("service %s: files are restored to %s, so it cannot start empty", name, clip(target))
			case restored[key]:
				s.Mounts = append(s.Mounts, Mount{volumeFor(key), target, v.ReadOnly, noCopy})
			case wanted && (v.Type == "volume" || v.Type == "bind"):
				volume := volumeFor(key)
				if !slices.Contains(a.EmptyVolumes, volume) {
					a.EmptyVolumes = append(a.EmptyVolumes, volume)
				}
				s.Mounts = append(s.Mounts, Mount{volume, target, v.ReadOnly, noCopy})
			default:
				add("service %s: the drill has no copy of what is mounted at %s; if the app can start without it, add %s:%s to app.start_empty", name, clip(target), name, clip(target))
			}
		}
		byName[name] = s
	}
	for _, m := range opt.StartEmpty {
		if !emptyUsed[m] {
			add("app.start_empty: %s is not a mount of the chosen services (write it as SERVICE:/path)", clip(m))
		}
	}
	for i, key := range restoreIDs {
		restores[i].Volume = volumeFor(key)
		a.Restores = append(a.Restores, restores[i])
	}
	return errors.Join(errs...)
}

// place finds the mount of a service that target is on: of all that hold it,
// the innermost one is what the app sees. It is nil if there is none that
// keeps files. hidden are the service's other mounts below target.
func place(s service, target string) (on *volume, hidden []string) {
	mounts := slices.Clone(s.Volumes)
	for _, t := range s.Tmpfs {
		where, _, _ := strings.Cut(t, ":")
		mounts = append(mounts, volume{Type: "tmpfs", Target: where})
	}
	for _, v := range mounts {
		at := path.Clean(v.Target)
		switch {
		case at == target || strings.HasPrefix(target, at+"/"):
			if on == nil || len(at) > len(path.Clean(on.Target)) {
				on = &v
			}
		case strings.HasPrefix(at, target+"/"):
			hidden = append(hidden, strings.TrimPrefix(at, target+"/"))
		}
	}
	if on != nil && on.Type != "volume" && on.Type != "bind" {
		return nil, nil
	}
	sort.Strings(hidden)
	return on, hidden
}

// order puts every service after the ones it depends on, and otherwise
// keeps the order the user gave.
func (a *App) order(byName map[string]Service, names []string) error {
	done, visiting := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if done[name] {
			return nil
		}
		if visiting[name] {
			return errors.New("depends_on goes in a circle")
		}
		visiting[name] = true
		s, ok := byName[name]
		if !ok {
			return fmt.Errorf("depends_on needs %s, which is not in app.services", clip(name))
		}
		for _, d := range s.DependsOn {
			if err := visit(d.Service); err != nil {
				return err
			}
		}
		done[name] = true
		a.Services = append(a.Services, s)
		return nil
	}
	for _, name := range names {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

// cleanPath reports whether p is an absolute path in its shortest form, and
// not the root itself.
func cleanPath(p string) bool { return len(p) > 1 && p[0] == '/' && path.Clean(p) == p }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
