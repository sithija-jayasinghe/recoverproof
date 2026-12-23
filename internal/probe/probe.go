// Package probe is the part of Recoverproof that runs inside a drill's
// network, in a container that holds only the Recoverproof program. The host
// cannot reach a sealed network, so this is what looks at it from within.
//
// It reads one Request from standard input and writes one Response. Pages
// and the text looked for can hold personal data, so a Response never does.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Command is the argument that makes the recoverproof program a probe. It is
// for Recoverproof itself, not for people.
const Command = "internal-probe"

// Request is what to look at.
type Request struct {
	// Sealed asks whether there is any way out of the network.
	Sealed bool
	Pages  []Page
	// RetryFor is how long a page may take to be right, for an app that is
	// still starting up.
	RetryFor time.Duration
}

// Page is one page to fetch, and what it must be like.
type Page struct {
	URL     string
	Headers map[string]string
	// Status is the expected status code.
	Status int
	// Contains is text that must be on the page. Empty means any page.
	Contains string
}

// Response is what was found.
type Response struct {
	// WaysOut lists what was reachable but should not be. It is only
	// meaningful when SealChecked is true.
	WaysOut     []string
	SealChecked bool
	// Pages has one entry for each page asked for: empty when the page was
	// right, or else what was wrong.
	Pages []string
	// Error says why the probe could not do its work.
	Error string
}

const (
	reachTimeout = 4 * time.Second
	pageTimeout  = 15 * time.Second
	pagePause    = 500 * time.Millisecond
	// maxPage is how much of a page is searched.
	maxPage = 10 << 20
)

// Run does what the request on in asks and writes the response to out.
func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	var req Request
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return errors.New("the probe got a request it does not understand")
	}
	var resp Response
	if req.Sealed {
		out, err := waysOut(ctx)
		if err != nil {
			resp.Error = err.Error()
		} else {
			resp.WaysOut, resp.SealChecked = out, true
		}
	}
	resp.Pages = make([]string, len(req.Pages))
	var wg sync.WaitGroup
	for i, p := range req.Pages {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp.Pages[i] = checkPage(ctx, p, req.RetryFor)
		}()
	}
	wg.Wait()
	return json.NewEncoder(out).Encode(resp)
}

// checkPage fetches a page until it is right or time is up, and says what
// was wrong the last time.
func checkPage(ctx context.Context, p Page, retryFor time.Duration) string {
	// A redirect is an answer to check, not one to follow.
	client := &http.Client{
		Timeout:       pageTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	deadline := time.Now().Add(retryFor)
	for {
		problem := fetch(ctx, client, p)
		if problem == "" || ctx.Err() != nil || time.Now().Add(pagePause).After(deadline) {
			return problem
		}
		time.Sleep(pagePause)
	}
}

func fetch(ctx context.Context, client *http.Client, p Page) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return "the address of the page is not usable"
	}
	req.Header.Set("User-Agent", "recoverproof")
	for k, v := range p.Headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "no answer: " + reason(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != p.Status {
		return fmt.Sprintf("got status %d, want %d", resp.StatusCode, p.Status)
	}
	if p.Contains == "" {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPage))
	if err != nil {
		return "the page broke off: " + reason(err)
	}
	// A page writes O'Brien as O&#39;Brien.
	if text := string(body); strings.Contains(text, p.Contains) || strings.Contains(html.UnescapeString(text), p.Contains) {
		return ""
	}
	return "the page does not contain the expected text"
}

// reason explains a network error without quoting an address or a header.
func reason(err error) string {
	var dns *net.DNSError
	var timeout net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "nothing is listening on that port"
	case errors.As(err, &dns):
		return "no such service"
	case errors.Is(err, context.Canceled):
		return "interrupted"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "it took too long"
	case errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET):
		return "the connection was closed"
	}
	return "the connection failed"
}

// waysOut looks for a way out of the network: in the system's own tables,
// and by trying. An error means that it could not tell.
func waysOut(ctx context.Context) ([]string, error) {
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil, errors.New("the probe cannot read its routes")
	}
	found, err := routesOut(string(routes))
	if err != nil {
		return nil, err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, errors.New("the probe cannot read its addresses")
	}
	own := ""
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		switch {
		case !ok || n.IP.IsLoopback():
		case n.IP.To4() == nil:
			found = append(found, "an IPv6 address")
		case own != "":
			found = append(found, "a second network")
		default:
			own = n.IP.String()
		}
	}
	if own == "" {
		return nil, errors.New("the probe is not on a network")
	}

	// First show that a connection would be noticed: to itself, over the
	// drill's network.
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(own, "0"))
	if err != nil {
		return nil, errors.New("the probe cannot open a port")
	}
	defer func() { _ = l.Close() }()
	if !reached(ctx, l.Addr().String()) {
		return nil, errors.New("the probe cannot even connect to itself")
	}
	tries := []struct {
		what string
		try  func() bool
	}{
		{"the internet", func() bool { return reached(ctx, "1.1.1.1:443") }},
		{"the cloud metadata service", func() bool { return reached(ctx, "169.254.169.254:80") }},
		{"outside names", func() bool {
			limited, cancel := context.WithTimeout(ctx, reachTimeout)
			defer cancel()
			_, err := net.DefaultResolver.LookupHost(limited, "example.com")
			return err == nil
		}},
	}
	hit := make([]bool, len(tries))
	var wg sync.WaitGroup
	for i, t := range tries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hit[i] = t.try()
		}()
	}
	wg.Wait()
	for i, t := range tries {
		if hit[i] {
			found = append(found, t.what)
		}
	}
	return found, ctx.Err()
}

// reached reports whether anything answered, a refusal included: only a
// machine that got the packet can refuse it.
func reached(ctx context.Context, address string) bool {
	c, err := (&net.Dialer{Timeout: reachTimeout}).DialContext(ctx, "tcp", address)
	if err == nil {
		_ = c.Close()
	}
	return err == nil || errors.Is(err, syscall.ECONNREFUSED)
}

// routesOut reads Linux's /proc/net/route. A sealed network has one route,
// to itself, with no gateway.
func routesOut(table string) ([]string, error) {
	lines := strings.Split(strings.TrimSpace(table), "\n")
	var found []string
	routes := 0
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 8 {
			return nil, errors.New("the probe cannot read its routes")
		}
		destination, err1 := strconv.ParseUint(f[1], 16, 32)
		gateway, err2 := strconv.ParseUint(f[2], 16, 32)
		if err1 != nil || err2 != nil {
			return nil, errors.New("the probe cannot read its routes")
		}
		routes++
		if destination == 0 || gateway != 0 {
			found = append(found, "a route through a gateway")
		}
	}
	if routes == 0 {
		return nil, errors.New("the probe is not on a network")
	}
	if routes > 1 && len(found) == 0 {
		found = append(found, "a second network")
	}
	return found, nil
}
