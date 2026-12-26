// Package appdrill starts a restored app in Docker and waits until it works.
package appdrill

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
)

// Database is the restored copy that the drill has already checked.
type Database struct {
	Path string
	// SHA256 is what the file hashed to when it was restored.
	SHA256 string
}

// Running is an app that has started and is ready.
type Running struct {
	// ReadyAfter is the time from starting the first service until every one
	// was ready.
	ReadyAfter time.Duration
	// Images maps each service to the ID of the image it ran.
	Images map[string]string
	// Containers maps each service to its container.
	Containers map[string]string
	// Restored says what the app got from each files backup.
	Restored []Restored

	// finishes marks the services that were meant to stop.
	finishes map[string]bool
}

// StillUp fails if a service has stopped since Start. A page can be right
// just before the app falls over.
func (r *Running) StillUp(ctx context.Context, p *docker.Project) error {
	var errs []error
	for name, container := range r.Containers {
		if r.finishes[name] {
			continue
		}
		state, err := p.State(ctx, container)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("service %s: %w", name, err))
		case state.OOMKilled:
			errs = append(errs, fmt.Errorf("service %s ran out of memory", name))
		case !state.Running:
			errs = append(errs, fmt.Errorf("service %s stopped (exit code %d)", name, state.ExitCode))
		}
	}
	return errors.Join(errs...)
}

const (
	// pollEvery is the pause between two looks at a service.
	pollEvery = 500 * time.Millisecond
	// healthTimeout is for a health check that sets no timeout: Docker's
	// own default.
	healthTimeout = 30 * time.Second
)

// Start gives the app its own copy of the database and of the files in sets,
// one for each of app.Restores. Then it starts the services and waits until
// all of them are ready, for at most within. The project must have its
// network. The caller removes the project, whatever happens here.
func Start(ctx context.Context, e *docker.Engine, p *docker.Project, app *compose.App, db Database, sets []*files.Set, within time.Duration) (*Running, error) {
	run := &Running{Containers: map[string]string{}}
	found, health, err := images(ctx, e, app)
	if err != nil {
		return nil, err
	}
	run.Images = map[string]string{}
	for name, image := range found {
		run.Images[name] = image.ID
	}
	volumes, restored, err := fillVolumes(ctx, p, app, db, sets)
	if err != nil {
		return nil, err
	}
	run.Restored = restored
	for _, s := range app.Services {
		c := docker.Container{
			// The image by ID, so that it is the one that was looked up.
			Name: s.Name, Aliases: s.Aliases, Image: run.Images[s.Name],
			Entrypoint: s.Entrypoint, Command: command(s, found[s.Name]), Env: s.Env,
			User: s.User, WorkDir: s.WorkDir, Init: s.Init, ReadOnly: s.ReadOnly, Tmpfs: s.Tmpfs,
		}
		for _, m := range s.Mounts {
			c.Mounts = append(c.Mounts, docker.Mount{Volume: volumes[m.Volume], Target: m.Target, ReadOnly: m.ReadOnly, NoCopy: m.NoCopy})
		}
		name, err := p.Create(ctx, c)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", s.Name, err)
		}
		run.Containers[s.Name] = name
	}

	began := time.Now()
	limited, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	w := &waiter{p: p, containers: run.Containers, health: health, services: map[string]compose.Service{}, finishes: map[string]bool{}, healthy: map[string]bool{}}
	for _, s := range app.Services {
		w.services[s.Name] = s
		for _, d := range s.DependsOn {
			if d.Condition == "service_completed_successfully" {
				w.finishes[d.Service] = true
			}
		}
	}
	err = w.startAll(limited, app.Services)
	if limited.Err() != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("the app was not ready within %s: %s", within, w.waitingFor)
	}
	if err != nil {
		return nil, err
	}
	run.ReadyAfter = time.Since(began)
	run.finishes = w.finishes
	return run, nil
}

// CheckImages fails if the app cannot be started from what is on this
// machine. Start does the same; this is for finding out early.
func CheckImages(ctx context.Context, e *docker.Engine, app *compose.App) error {
	_, _, err := images(ctx, e, app)
	return err
}

// images looks up each service's image and health check.
func images(ctx context.Context, e *docker.Engine, app *compose.App) (found map[string]*docker.Image, health map[string][]string, err error) {
	found, health = map[string]*docker.Image{}, map[string][]string{}
	var errs []error
	for _, s := range app.Services {
		image, err := e.FindImage(ctx, s.Image)
		if err != nil {
			errs = append(errs, fmt.Errorf("service %s: %w", s.Name, err))
			continue
		}
		found[s.Name] = image
		health[s.Name] = healthTest(s.Health, image.Health)
	}
	for _, s := range app.Services {
		for _, d := range s.DependsOn {
			if d.Condition == "service_healthy" && found[d.Service] != nil && health[d.Service] == nil {
				errs = append(errs, fmt.Errorf("service %s waits for %s to be healthy, but %s has no health check", s.Name, d.Service, d.Service))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, nil, err
	}
	return found, health, nil
}

// command is what a service runs after its entrypoint, or nil for what the
// image says. Compose reads "entrypoint: []" as the image's command without
// the image's entrypoint; docker create would drop both.
func command(s compose.Service, image *docker.Image) []string {
	if s.Entrypoint != nil && len(s.Entrypoint) == 0 && len(s.Command) == 0 {
		return image.Command
	}
	return s.Command
}

// healthTest is the check to run: the one in the Compose file, or else the
// image's own. It is nil when there is none.
func healthTest(h *compose.Health, image []string) []string {
	test := image
	if h != nil {
		if h.Disabled {
			return nil
		}
		if len(h.Test) > 0 {
			test = h.Test
		}
	}
	switch {
	case len(test) == 2 && test[0] == "CMD-SHELL":
		return []string{"/bin/sh", "-c", test[1]}
	case len(test) > 1 && test[0] == "CMD":
		return test[1:]
	}
	return nil
}

type waiter struct {
	p          *docker.Project
	services   map[string]compose.Service
	containers map[string]string
	health     map[string][]string
	// finishes marks services that are meant to do their work and stop.
	finishes map[string]bool
	healthy  map[string]bool
	// waitingFor says what is not ready yet.
	waitingFor string
}

func (w *waiter) startAll(ctx context.Context, services []compose.Service) error {
	for _, s := range services {
		for _, d := range s.DependsOn {
			switch d.Condition {
			case "service_healthy", "service_completed_successfully":
				if err := w.ready(ctx, d.Service); err != nil {
					return err
				}
			}
		}
		w.waitingFor = "service " + s.Name + " was starting"
		if err := w.p.Start(ctx, w.containers[s.Name]); err != nil {
			return fmt.Errorf("service %s: %w", s.Name, err)
		}
	}
	for _, s := range services {
		if err := w.ready(ctx, s.Name); err != nil {
			return err
		}
	}
	// A service may have stopped while the drill was waiting for another.
	for _, s := range services {
		if _, err := w.look(ctx, s.Name); err != nil {
			return err
		}
	}
	return nil
}

// ready waits until a service is healthy, or has finished if that is its
// job, or is running if it has no health check.
func (w *waiter) ready(ctx context.Context, name string) error {
	for {
		ok, err := w.look(ctx, name)
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// look checks a service once. An error means that it will not get ready.
func (w *waiter) look(ctx context.Context, name string) (bool, error) {
	state, err := w.p.State(ctx, w.containers[name])
	if err != nil {
		return false, fmt.Errorf("service %s: %w", name, err)
	}
	switch {
	case state.Running && w.finishes[name]:
		w.waitingFor = "service " + name + " had not finished"
		return false, nil
	case state.Running && w.health[name] == nil, state.Running && w.healthy[name]:
		return true, nil
	case state.Running:
		w.waitingFor = "the health check of service " + name + " had not passed"
		timeout := healthTimeout
		if h := w.services[name].Health; h != nil && h.Timeout > 0 {
			timeout = h.Timeout
		}
		ok, err := w.p.Exec(ctx, w.containers[name], timeout, w.health[name])
		w.healthy[name] = ok
		return ok, err
	case state.OOMKilled:
		return false, fmt.Errorf("service %s ran out of memory", name)
	case w.finishes[name] && state.ExitCode == 0:
		return true, nil
	default:
		return false, fmt.Errorf("service %s stopped (exit code %d)", name, state.ExitCode)
	}
}
