package appdrill

import (
	"archive/tar"
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/probe"
)

// Smoke is one page of the app to check.
type Smoke struct {
	Service string
	Port    int
	// Path starts with a slash and can have a query.
	Path string
	// Headers are sent along. "Host" sets the name the app thinks it is
	// reached by.
	Headers map[string]string
	// Status is the expected status code.
	Status int
	// Contains is text that must be on the page. Empty means any page.
	Contains string
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// URL checks the smoke test and returns the page's address in the drill.
func (s Smoke) URL() (string, error) {
	if s.Port < 1 || s.Port > 65535 {
		return "", errors.New("port must be from 1 to 65535")
	}
	if s.Status < 100 || s.Status > 599 {
		return "", errors.New("status must be from 100 to 599")
	}
	if !strings.HasPrefix(s.Path, "/") {
		return "", errors.New("path must start with /")
	}
	base := "http://" + net.JoinHostPort(s.Service, strconv.Itoa(s.Port))
	u, err := url.Parse(base + s.Path)
	if err != nil || u.Scheme+"://"+u.Host != base || u.User != nil || u.Fragment != "" {
		return "", errors.New("path is not usable")
	}
	for k, v := range s.Headers {
		if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n\x00") {
			return "", errors.New("headers are not usable")
		}
	}
	return u.String(), nil
}

// Prober looks at a drill's network from inside.
type Prober struct {
	project *docker.Project
	image   string
	runs    int
}

// NewProber makes the probe's image from the Recoverproof program at path.
func NewProber(ctx context.Context, p *docker.Project, program string) (*Prober, error) {
	f, err := os.Open(program) // #nosec G304 -- this program itself, or a test's build of it.
	if err != nil {
		return nil, fmt.Errorf("cannot read the Recoverproof program: %w", err)
	}
	defer func() { _ = f.Close() }()
	if err := runsAlone(f); err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("cannot read the Recoverproof program: %w", err)
	}
	r, w := io.Pipe()
	go func() {
		t := tar.NewWriter(w)
		err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "recoverproof", Mode: 0o755, Size: fi.Size()})
		if err == nil {
			_, err = io.Copy(t, f)
		}
		_ = w.CloseWithError(errors.Join(err, t.Close()))
	}()
	image, err := p.ImportImage(ctx, "probe", r)
	_ = r.Close()
	if err != nil {
		return nil, err
	}
	return &Prober{project: p, image: image}, nil
}

// runsAlone fails for a program that needs system libraries, because the
// probe's container has none.
func runsAlone(f io.ReaderAt) error {
	e, err := elf.NewFile(f)
	if err != nil {
		return errors.New("this Recoverproof program is not a Linux program")
	}
	for _, p := range e.Progs {
		if p.Type == elf.PT_INTERP {
			return errors.New("this build of Recoverproof needs system libraries and cannot run app drills; use a released binary, or build it with CGO_ENABLED=0")
		}
	}
	return nil
}

func (b *Prober) ask(ctx context.Context, req probe.Request) (*probe.Response, error) {
	in, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	b.runs++
	out, err := b.project.RunOnce(ctx, docker.Container{
		Name: fmt.Sprintf("recoverproof-probe-%d", b.runs), Image: b.image,
		Command: []string{"/recoverproof", probe.Command}, Locked: true,
	}, bytes.NewReader(in))
	if err != nil {
		return nil, fmt.Errorf("the probe did not work: %w", err)
	}
	var resp probe.Response
	if err := json.Unmarshal([]byte(out), &resp); err != nil || len(resp.Pages) != len(req.Pages) {
		return nil, errors.New("the probe gave no usable answer")
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	return &resp, nil
}

// Sealed fails unless the drill's network is proven to have no way out. Call
// it before Start.
func (b *Prober) Sealed(ctx context.Context) error {
	subnet, err := b.project.Subnet(ctx)
	if err != nil {
		return err
	}
	if err := hostIsOff(subnet); err != nil {
		return err
	}
	resp, err := b.ask(ctx, probe.Request{Sealed: true})
	if err != nil {
		return err
	}
	if !resp.SealChecked {
		return errors.New("the probe did not check the network")
	}
	if len(resp.WaysOut) > 0 {
		slices.Sort(resp.WaysOut)
		return fmt.Errorf("the drill's network is not closed; it has or reaches %s", strings.Join(slices.Compact(resp.WaysOut), ", "))
	}
	return nil
}

// hostIsOff fails if this machine has an address on the network, where the
// app could reach its services.
func hostIsOff(subnet *net.IPNet) error {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("cannot read this machine's addresses: %w", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && subnet.Contains(n.IP) {
			return errors.New("the drill's network is not closed; it reaches this machine")
		}
	}
	return nil
}

// Pages checks the app's pages, each for at most retryFor. It returns one
// result per page: nil when the page was right.
func (b *Prober) Pages(ctx context.Context, pages []Smoke, retryFor time.Duration) ([]error, error) {
	req := probe.Request{RetryFor: retryFor}
	for i, s := range pages {
		u, err := s.URL()
		if err != nil {
			return nil, fmt.Errorf("smoke test %d: %w", i+1, err)
		}
		req.Pages = append(req.Pages, probe.Page{URL: u, Headers: s.Headers, Status: s.Status, Contains: s.Contains})
	}
	resp, err := b.ask(ctx, req)
	if err != nil {
		return nil, err
	}
	results := make([]error, len(pages))
	for i, problem := range resp.Pages {
		if problem != "" {
			results[i] = errors.New(problem)
		}
	}
	return results, nil
}
