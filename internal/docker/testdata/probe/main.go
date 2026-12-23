// Command probe runs inside a container to find out what it can reach. The
// tests build it as a static binary and put it in an otherwise empty image.
//
//	probe serve ADDR          answer every HTTP request with "hello from probe"
//	probe reach TARGET...     print a JSON result for each target
//
// Targets are tcp:HOST:PORT, udpdns:HOST (a DNS question sent straight to
// that server), name:HOST (a lookup through the container's own resolver),
// and http://HOST:PORT/PATH.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

const wait = 4 * time.Second

type result struct {
	Target string `json:"target"`
	// Reached is true when anything answered, a refusal included: only a
	// machine that got the packet can refuse it.
	Reached bool   `json:"reached"`
	Detail  string `json:"detail"`
}

type output struct {
	Addresses []string `json:"addresses"`
	Results   []result `json:"results"`
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: probe serve ADDR | probe reach TARGET...")
		os.Exit(2)
	}
	if os.Args[1] == "serve" {
		err := http.ListenAndServe(os.Args[2], http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "hello from probe")
		}))
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	targets := os.Args[2:]
	out := output{Results: make([]result, len(targets))}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		out.Addresses = append(out.Addresses, a.String())
	}
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			detail, err := reach(t)
			out.Results[i] = result{Target: t, Reached: err == nil || errors.Is(err, syscall.ECONNREFUSED), Detail: detail}
			if err != nil {
				out.Results[i].Detail = err.Error()
			}
		}()
	}
	wg.Wait()
	_ = json.NewEncoder(os.Stdout).Encode(out)
}

func reach(target string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	kind, rest, _ := strings.Cut(target, ":")
	switch kind {
	case "tcp":
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", rest)
		if err != nil {
			return "", err
		}
		_ = c.Close()
		return "connected", nil
	case "udpdns":
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "udp", net.JoinHostPort(rest, "53"))
		}}
		ips, err := r.LookupHost(ctx, "example.com")
		return strings.Join(ips, " "), err
	case "name":
		ips, err := net.DefaultResolver.LookupHost(ctx, rest)
		return strings.Join(ips, " "), err
	case "http":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Sprintf("%d %s", resp.StatusCode, b), err
	}
	return "", errors.New("unknown target kind")
}
