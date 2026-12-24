package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"time"
)

// Image is an image that is already on this machine.
type Image struct {
	// ID is the hash of the image, which does not change when a tag moves.
	ID string
	// Health is the image's own health check, in Docker's form, or nil.
	Health []string
	// Command is what the image runs by default, after its entrypoint.
	Command []string
}

// FindImage looks up an image without downloading it.
func (e *Engine) FindImage(ctx context.Context, name string) (*Image, error) {
	if name == "" || strings.HasPrefix(name, "-") {
		return nil, errors.New("not a usable image name")
	}
	var got []struct {
		ID     string
		Config struct {
			Cmd         []string
			Healthcheck struct{ Test []string }
		}
	}
	if err := e.runJSON(ctx, &got, "image", "inspect", name); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("the image %s is not on this machine, and a drill does not download images; run docker pull first", truncate(name, 200))
	}
	if len(got) != 1 || got[0].ID == "" {
		return nil, errors.New("docker did not describe the image")
	}
	return &Image{ID: got[0].ID, Health: got[0].Config.Healthcheck.Test, Command: got[0].Config.Cmd}, nil
}

// ImportImage makes an image for the drill out of a tar archive, and returns
// its name. It is removed with the rest of the drill.
func (p *Project) ImportImage(ctx context.Context, name string, archive io.Reader) (string, error) {
	if !partName.MatchString(name) {
		return "", fmt.Errorf("%q cannot be used as a name", truncate(name, 60))
	}
	full := p.ID + ":" + name
	args := []string{"import"}
	for _, l := range p.labels() {
		if l != "--label" {
			args = append(args, "--change", "LABEL "+l)
		}
	}
	_, err := p.engine.runInput(ctx, archive, append(args, "-", full)...)
	return full, err
}

// maxOutput is more than any container of the drill's own has to say.
const maxOutput = 1 << 20

// RunOnce runs a container of the drill's own to its end, with in as its
// input, and returns what it printed. Input is not visible to other users of
// the machine, as arguments would be.
func (p *Project) RunOnce(ctx context.Context, c Container, in io.Reader) (string, error) {
	c.input = true
	name, err := p.Create(ctx, c)
	if err != nil {
		return "", err
	}
	out, err := p.engine.runInput(ctx, in, "start", "--attach", "--interactive", name)
	if err == nil && len(out) > maxOutput {
		err = errors.New("it printed too much")
	}
	return out, err
}

// Subnet returns the range of addresses of the drill's network.
func (p *Project) Subnet(ctx context.Context) (*net.IPNet, error) {
	if p.network == "" {
		return nil, errors.New("the drill has no network yet")
	}
	out, err := p.engine.run(ctx, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}", p.network)
	if err != nil {
		return nil, err
	}
	// One range, IPv4: CreateNetwork asked for no more.
	_, subnet, err := net.ParseCIDR(strings.TrimSpace(out))
	if err != nil {
		return nil, errors.New("docker did not say which addresses the drill's network has")
	}
	return subnet, nil
}

// CopyInto unpacks a tar archive into a folder of a container, which does
// not have to be running.
func (p *Project) CopyInto(ctx context.Context, container, folder string, archive io.Reader) error {
	if err := p.owns(container); err != nil {
		return err
	}
	_, err := p.engine.runInput(ctx, archive, "cp", "-", container+":"+folder)
	return err
}

func (p *Project) owns(container string) error {
	if !strings.HasPrefix(container, p.ID+"-") {
		return errors.New("that container is not part of this drill")
	}
	return nil
}

// maxLogs is how much of a container's log is kept, counted from its end.
const maxLogs = "5000"

// Logs writes what a service printed to w. That can hold personal data, so
// it is only for a file that the user asked for.
func (p *Project) Logs(ctx context.Context, service string, w io.Writer) error {
	full, err := p.name(service)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, p.engine.program, "logs", "--tail", maxLogs, full) // #nosec G204 -- the user's docker, for the drill's own container.
	cmd.Env = p.engine.env
	cmd.Stdout, cmd.Stderr = w, w
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return errors.New("docker could not read the log of service " + service)
	}
	return nil
}

// State is how a container is doing.
type State struct {
	Running   bool
	ExitCode  int
	OOMKilled bool
}

// State reads how a container is doing.
func (p *Project) State(ctx context.Context, container string) (State, error) {
	var s State
	if err := p.owns(container); err != nil {
		return s, err
	}
	return s, p.engine.runJSON(ctx, &s, "container", "inspect", "--format", "{{json .State}}", container)
}

// Exec runs a command in a running container and reports whether it
// succeeded. What it prints is dropped, because it can hold personal data.
func (p *Project) Exec(ctx context.Context, container string, timeout time.Duration, command []string) (bool, error) {
	if err := p.owns(container); err != nil {
		return false, err
	}
	limited, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(limited, p.engine.program, append([]string{"exec", container}, command...)...) // #nosec G204 -- the user's docker, in the drill's own container.
	cmd.Env = p.engine.env
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil, nil
}
