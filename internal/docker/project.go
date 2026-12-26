package docker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// drillLabel marks everything a drill creates. Its value is the drill's
	// ID.
	drillLabel = "io.github.sithija-jayasinghe.recoverproof.drill"
	// expiresLabel holds the time after which the drill cannot be running.
	expiresLabel = "io.github.sithija-jayasinghe.recoverproof.expires"
	// expiryMargin covers what a drill does after its timeout.
	expiryMargin = time.Hour
)

// Project is what one drill creates in Docker. Names are never taken from
// the user's app, so they cannot clash with a live copy of it.
type Project struct {
	ID string

	engine  *Engine
	dir     string
	expires string
	network string
}

// NewProject prepares a project for a drill that ends by deadline. dir is a
// private directory for short-lived files.
func (e *Engine) NewProject(dir string, deadline time.Time) (*Project, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &Project{
		ID:      "recoverproof-drill-" + hex.EncodeToString(b),
		engine:  e,
		dir:     dir,
		expires: deadline.Add(expiryMargin).UTC().Format(time.RFC3339),
	}, nil
}

func (p *Project) labels() []string {
	return []string{"--label", drillLabel + "=" + p.ID, "--label", expiresLabel + "=" + p.expires}
}

// CreateNetwork makes the drill's network. "internal" removes the route to
// the outside, but leaves the host itself at the gateway address; the
// "isolated" gateway mode removes that too.
func (p *Project) CreateNetwork(ctx context.Context) error {
	const mode = "com.docker.network.bridge.gateway_mode_ipv4"
	args := append([]string{"network", "create", "--driver", "bridge", "--internal", "--ipv6=false", "--opt", mode + "=isolated"}, p.labels()...)
	if _, err := p.engine.run(ctx, append(args, p.ID)...); err != nil {
		return err
	}
	// Trust what Docker made, not what it was asked for.
	var got []struct {
		Internal   bool
		EnableIPv6 bool
		Options    map[string]string
	}
	if err := p.engine.runJSON(ctx, &got, "network", "inspect", p.ID); err != nil {
		return err
	}
	if len(got) != 1 || !got[0].Internal || got[0].EnableIPv6 || got[0].Options[mode] != "isolated" {
		return errors.New("docker did not make an isolated network")
	}
	p.network = p.ID
	return nil
}

// CreateVolume makes an empty volume and returns its full name.
func (p *Project) CreateVolume(ctx context.Context, name string) (string, error) {
	full, err := p.name(name)
	if err != nil {
		return "", err
	}
	_, err = p.engine.run(ctx, append(append([]string{"volume", "create"}, p.labels()...), full)...)
	return full, err
}

// Container describes one container. There is no way to ask for host
// networking, privileges, devices or host directories.
type Container struct {
	// Name is also how other containers in the drill reach this one.
	Name string
	// Aliases are other names for it.
	Aliases []string
	Image   string
	// Entrypoint and Command replace the image's own when they are not nil.
	Entrypoint []string
	Command    []string
	Env        map[string]string
	// User and WorkDir replace the image's own when they are not empty.
	User    string
	WorkDir string
	// Init runs a small init process in front of the command.
	Init     bool
	ReadOnly bool
	// Tmpfs are paths kept in memory, with docker's options, if any.
	Tmpfs  []string
	Mounts []Mount
	// Locked is for containers that need nothing from the system: no
	// capabilities, no root, a read-only filesystem.
	Locked bool

	// input keeps standard input open, for RunOnce.
	input bool
}

// Mount puts a volume from CreateVolume at a path in the container.
type Mount struct {
	Volume   string
	Target   string
	ReadOnly bool
	// NoCopy keeps an empty volume empty. Docker would fill it with what the
	// image has at Target.
	NoCopy bool
}

var (
	// partName allows every name that Compose allows for a service, up to the
	// longest that other services can look up.
	partName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,62}$`)
	hostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func (p *Project) name(part string) (string, error) {
	if !partName.MatchString(part) {
		return "", fmt.Errorf("%q cannot be used as a name", truncate(part, 60))
	}
	return p.ID + "-" + part, nil
}

// Create makes a container without starting it, and returns its full name.
func (p *Project) Create(ctx context.Context, c Container) (string, error) {
	if p.network == "" {
		return "", errors.New("the drill has no network yet")
	}
	full, err := p.name(c.Name)
	if err != nil {
		return "", err
	}
	if c.Image == "" || strings.HasPrefix(c.Image, "-") {
		return "", errors.New("the container has no usable image name")
	}
	args := append([]string{"create", "--name", full}, p.labels()...)
	args = append(args,
		"--network", p.network, "--network-alias", c.Name,
		// Nothing is downloaded during a drill.
		"--pull", "never",
		// The engine's default may ship logs to another machine. These stay
		// here and go away with the container.
		"--log-driver", "json-file", "--log-opt", "max-size=10m",
		"--restart", "no",
		// The drill runs the health check itself: see Exec.
		"--no-healthcheck",
		"--security-opt", "no-new-privileges",
		"--cap-drop", "NET_RAW", "--cap-drop", "MKNOD",
		"--pids-limit", "512", "--memory", "2g", "--cpus", p.engine.cpuLimit(),
	)
	if c.Locked {
		c.User, c.ReadOnly = "65534:65534", true
		args = append(args, "--cap-drop", "ALL")
	}
	for _, alias := range c.Aliases {
		if !hostName.MatchString(alias) {
			return "", fmt.Errorf("%q cannot be used as a name", truncate(alias, 60))
		}
		args = append(args, "--network-alias", alias)
	}
	for _, m := range c.Mounts {
		// A comma would add options to the mount.
		if !strings.HasPrefix(m.Volume, p.ID+"-") || !strings.HasPrefix(m.Target, "/") || strings.ContainsAny(m.Target, ",\"\n") {
			return "", fmt.Errorf("cannot mount a volume at %q", truncate(m.Target, 100))
		}
		mount := "type=volume,source=" + m.Volume + ",target=" + m.Target
		if m.ReadOnly {
			mount += ",readonly"
		}
		if m.NoCopy {
			mount += ",volume-nocopy"
		}
		args = append(args, "--mount", mount)
	}
	// The value is joined to the option, so it cannot become another one.
	for _, o := range []struct{ option, value string }{{"--user", c.User}, {"--workdir", c.WorkDir}} {
		if o.value != "" {
			args = append(args, o.option+"="+o.value)
		}
	}
	for _, t := range c.Tmpfs {
		args = append(args, "--tmpfs="+t)
	}
	if c.input {
		args = append(args, "--interactive")
	}
	if c.Init {
		args = append(args, "--init")
	}
	if c.ReadOnly {
		args = append(args, "--read-only")
	}
	command := c.Command
	if c.Entrypoint != nil {
		// docker takes one word here; the rest goes in front of the command.
		// An empty word removes the image's entrypoint.
		first := ""
		if len(c.Entrypoint) > 0 {
			first, command = c.Entrypoint[0], append(append([]string{}, c.Entrypoint[1:]...), command...)
		}
		args = append(args, "--entrypoint="+first)
	}
	if len(c.Env) > 0 {
		// In a file, because arguments are visible to every user.
		file, err := p.envFile(c.Env)
		if err != nil {
			return "", err
		}
		defer func() { _ = os.Remove(file) }()
		args = append(args, "--env-file", file)
	}
	if _, err := p.engine.run(ctx, append(append(args, c.Image), command...)...); err != nil {
		return "", err
	}
	return full, p.checkSealed(ctx, full)
}

// envFile writes the variables the way docker reads them: one NAME=value
// per line, with no quoting.
func (p *Project) envFile(env map[string]string) (string, error) {
	var b strings.Builder
	for _, k := range sortedKeys(env) {
		if !envName.MatchString(k) {
			return "", fmt.Errorf("%q is not a usable variable name", truncate(k, 60))
		}
		if strings.ContainsAny(env[k], "\r\n\x00") {
			return "", fmt.Errorf("the value of %s has a line break, which docker cannot pass on", k)
		}
		b.WriteString(k + "=" + env[k] + "\n")
	}
	f, err := os.CreateTemp(p.dir, "env-")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(b.String())
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return filepath.Clean(f.Name()), nil
}

// checkSealed makes sure a created container is on the drill's network and
// on no other, before it can run.
func (p *Project) checkSealed(ctx context.Context, name string) error {
	var got []struct {
		HostConfig struct {
			NetworkMode string
			Privileged  bool
		}
		NetworkSettings struct{ Networks map[string]any }
	}
	if err := p.engine.runJSON(ctx, &got, "container", "inspect", name); err != nil {
		return err
	}
	if len(got) == 1 && !got[0].HostConfig.Privileged && got[0].HostConfig.NetworkMode == p.network && len(got[0].NetworkSettings.Networks) == 1 {
		if _, ok := got[0].NetworkSettings.Networks[p.network]; ok {
			return nil
		}
	}
	return errors.New("docker did not keep the container on the drill's network")
}

// Start starts a container made by Create.
func (p *Project) Start(ctx context.Context, name string) error {
	if err := p.owns(name); err != nil {
		return err
	}
	_, err := p.engine.run(ctx, "start", name)
	return err
}

// Remove removes everything the drill created and fails if anything is left.
func (p *Project) Remove(ctx context.Context) error {
	return p.engine.removeLabelled(ctx, drillLabel+"="+p.ID)
}

// Sweep removes what drills left behind when they were killed. It only
// touches things with the drill label and an expiry time in the past, so a
// drill that is still running is left alone.
func (e *Engine) Sweep(ctx context.Context, now time.Time) error {
	expired := map[string]bool{}
	for _, k := range kinds {
		ids, err := e.list(ctx, k, drillLabel)
		if err != nil {
			return err
		}
		for _, id := range ids {
			out, err := e.run(ctx, k.name, "inspect", "--format",
				`{{index `+k.labels+` "`+drillLabel+`"}} {{index `+k.labels+` "`+expiresLabel+`"}}`, id)
			if err != nil {
				continue // Another drill may have just removed it.
			}
			drill, expires, _ := strings.Cut(out, " ")
			if t, err := time.Parse(time.RFC3339, expires); err == nil && now.After(t) && drill != "" {
				expired[drill] = true
			}
		}
	}
	var errs []error
	for _, drill := range sortedKeys(expired) {
		errs = append(errs, e.removeLabelled(ctx, drillLabel+"="+drill))
	}
	return errors.Join(errs...)
}

type kind struct {
	name string
	// labels is where docker inspect keeps this kind's labels.
	labels string
	list   []string
	remove []string
}

// kinds is in the order things can be removed: a network or volume cannot
// go while a container uses it. -v also removes the unnamed volumes that an
// image asks for, which carry no label.
var kinds = []kind{
	{"container", ".Config.Labels", []string{"ps", "--all", "--quiet", "--no-trunc"}, []string{"rm", "--force", "--volumes"}},
	{"network", ".Labels", []string{"network", "ls", "--quiet", "--no-trunc"}, []string{"network", "rm"}},
	{"volume", ".Labels", []string{"volume", "ls", "--quiet"}, []string{"volume", "rm"}},
	{"image", ".Config.Labels", []string{"image", "ls", "--quiet", "--no-trunc"}, []string{"image", "rm", "--force"}},
}

func (e *Engine) list(ctx context.Context, k kind, label string) ([]string, error) {
	out, err := e.run(ctx, append(append([]string{}, k.list...), "--filter", "label="+label)...)
	return strings.Fields(out), err
}

func (e *Engine) removeLabelled(ctx context.Context, label string) error {
	var errs []error
	for _, k := range kinds {
		ids, err := e.list(ctx, k, label)
		if err == nil && len(ids) > 0 {
			_, err = e.run(ctx, append(append([]string{}, k.remove...), ids...)...)
		}
		// What counts is whether anything is left, not whether each
		// removal went without complaint.
		left, listErr := e.list(ctx, k, label)
		if listErr != nil {
			errs = append(errs, listErr)
		} else if len(left) > 0 {
			if err == nil {
				err = errors.New("docker gave no reason")
			}
			errs = append(errs, fmt.Errorf("%d %s(s) of the drill could not be removed: %w", len(left), k.name, err))
		}
	}
	return errors.Join(errs...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
