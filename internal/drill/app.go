package drill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/appdrill"
	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

const (
	// cleanupTime is how long removing the app may take. It is on top of the
	// drill's own time, because restored data must not stay behind.
	cleanupTime = 2 * time.Minute
	// pageTime is how long a page may take to become right after the app is
	// ready.
	pageTime = 10 * time.Second
	// maxEnvFile is far more than any drill's variables need.
	maxEnvFile = 1 << 20
)

// appSteps names the checks that follow the restore, in order.
func appSteps(a *config.App) []string {
	steps := []string{"app.sealed", "app.start"}
	for _, p := range a.Pages {
		steps = append(steps, "app.page."+p.Name)
	}
	return append(steps, "app.still_up")
}

// appRun is the part of a drill that starts the app.
type appRun struct {
	d       *run
	dir     string
	engine  *docker.Engine
	app     *compose.App
	project *docker.Project
	// usable is true when every precheck passed.
	usable bool
}

// prepareApp checks everything about the app that does not need its data.
func (d *run) prepareApp(ctx context.Context) *appRun {
	a := &appRun{d: d}
	d.r.App = &report.App{Images: map[string]string{}}
	a.usable = d.stepNote("precheck.docker", "precheck", func() (string, error) {
		var err error
		if a.dir, err = newSandbox(d.opt.TempDir, time.Now().Add(time.Duration(d.cfg.Timeout))); err != nil {
			return "", fmt.Errorf("cannot create a private directory: %w", err)
		}
		if a.engine, err = docker.Find(ctx, a.dir); err != nil {
			return "", err
		}
		d.r.App.Docker = a.engine.String()
		return a.engine.String(), nil
	}) && d.step("precheck.app", "precheck", func() error {
		// Killed drills leave restored data in Docker too.
		if err := a.engine.Sweep(ctx, time.Now()); err != nil {
			return fmt.Errorf("cannot remove what an earlier drill left behind: %w", err)
		}
		env, err := readEnv(d.cfg.App.EnvFile)
		if err != nil {
			return err
		}
		a.app, err = compose.Load(ctx, a.engine, d.cfg.App.ComposeFile, compose.Options{
			Services: d.cfg.App.Services, Env: env, Database: d.cfg.App.Database, StartEmpty: d.cfg.App.StartEmpty,
			Restore: restorePlaces(d.cfg),
		})
		if err != nil {
			return err
		}
		return appdrill.CheckImages(ctx, a.engine, a.app)
	})
	return a
}

func readEnv(name string) (map[string]string, error) {
	if name == "" {
		return map[string]string{}, nil
	}
	fi, err := os.Stat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxEnvFile {
		return nil, errors.New("cannot read app.env_file")
	}
	data, err := os.ReadFile(name) // #nosec G304 -- the path is from the user's own config.
	if err != nil {
		return nil, errors.New("cannot read app.env_file")
	}
	return compose.ParseEnv(data)
}

// execute starts the app on the restored database and files, and checks its
// pages.
func (a *appRun) execute(ctx context.Context, cp copyResult, fr *filesRun) {
	d := a.d
	steps := appSteps(d.cfg.App)
	var prober *appdrill.Prober
	if !d.step("app.sealed", "app", func() error {
		var err error
		if a.project, err = a.engine.NewProject(a.dir, time.Now().Add(time.Duration(d.cfg.Timeout))); err != nil {
			return err
		}
		if err = a.project.CreateNetwork(ctx); err != nil {
			return err
		}
		program := d.opt.Program
		if program == "" {
			if program, err = os.Executable(); err != nil {
				return fmt.Errorf("cannot find the Recoverproof program: %w", err)
			}
		}
		if prober, err = appdrill.NewProber(ctx, a.project, program); err != nil {
			return err
		}
		return prober.Sealed(ctx)
	}) {
		d.appNotRun(steps[1:], "the drill's network is not proven to be closed")
		return
	}

	if d.cfg.App.Logs != "" {
		defer a.keepLogs()
	}
	var running *appdrill.Running
	if !d.stepNote("app.start", "app", func() (string, error) {
		var err error
		running, err = appdrill.Start(ctx, a.engine, a.project, a.app,
			appdrill.Database{Path: cp.path, SHA256: cp.sha256}, fr.sets(), time.Duration(d.cfg.App.ReadyWithin))
		if err != nil {
			return "", err
		}
		fr.given(running.Restored)
		seconds := running.ReadyAfter.Seconds()
		d.r.App.ReadySeconds, d.r.App.Images = &seconds, running.Images
		return fmt.Sprintf("%d service(s) ready after %s", len(running.Containers), running.ReadyAfter.Round(time.Millisecond)), nil
	}) {
		d.appNotRun(steps[2:], "the app did not start")
		return
	}

	pages := make([]appdrill.Smoke, len(d.cfg.App.Pages))
	for i, p := range d.cfg.App.Pages {
		pages[i] = p.Smoke()
	}
	began := d.opt.Now()
	results, err := prober.Pages(ctx, pages, pageTime)
	took := d.opt.Now().Sub(began)
	for i, p := range d.cfg.App.Pages {
		result := err
		if err == nil {
			result = results[i]
		}
		d.record("app.page."+p.Name, "app", took, result)
	}
	d.step("app.still_up", "app", func() error { return running.StillUp(ctx, a.project) })
}

// keepLogs writes what the app printed to the file the user named, readable
// only by the user. It says so in the report when it cannot: somebody who
// asked for the logs is looking for a reason.
func (a *appRun) keepLogs() {
	fail := func(err error) {
		a.d.fail("app.logs", "app", fmt.Sprintf("cannot write app.logs: %v", err))
	}
	// Not over an existing file's permissions, or through a link.
	name := a.d.cfg.App.Logs
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		fail(errors.New("cannot replace the old file"))
		return
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- the path is from the user's own config.
	if err != nil {
		fail(errors.New("cannot create the file"))
		return
	}
	// The drill may have run out of time or been interrupted.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, s := range a.app.Services {
		_, _ = fmt.Fprintf(f, "== %s\n", s.Name)
		if err := a.project.Logs(ctx, s.Name, f); err != nil {
			_, _ = fmt.Fprintln(f, "(no log: the service was not created)")
		}
	}
	if err := f.Close(); err != nil {
		fail(errors.New("cannot write the file"))
	}
}

// close removes everything the app drill made. What is left holds restored
// data, so failing to remove it fails the drill.
func (a *appRun) close() {
	if a.project != nil {
		// The drill may have run out of time or been interrupted.
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTime)
		defer cancel()
		if err := a.project.Remove(ctx); err != nil {
			a.d.fail("cleanup.app", "cleanup", fmt.Sprintf("cannot remove the app and its data: %v", err))
		}
	}
	if a.dir != "" {
		if err := removeAll(a.dir); err != nil {
			a.d.fail("cleanup.app_files", "cleanup", fmt.Sprintf("cannot remove the app drill's files: %v", err))
		}
	}
}

func (d *run) appNotRun(steps []string, why string) {
	for _, name := range steps {
		d.fail(name, "app", "not run: "+why)
	}
}
