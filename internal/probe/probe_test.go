package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func ask(t *testing.T, req Request) Response {
	t.Helper()
	in, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), bytes.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "s3cr3t") {
		t.Errorf("the response shows something private: %s", out.String())
	}
	var resp Response
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPages(t *testing.T) {
	var slow atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			fmt.Fprint(w, "Lead: s3cr3t O&#39;Brien &amp; Co")
		case "/host":
			fmt.Fprint(w, "host="+r.Host+" header="+r.Header.Get("X-Forwarded-Proto"))
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/slow":
			if slow.Add(1) < 3 {
				http.Error(w, "s3cr3t", http.StatusBadGateway)
			}
		case "/broken":
			http.Error(w, "s3cr3t trace", http.StatusInternalServerError)
		case "/cut":
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, "s3cr3t")
		}
	}))
	t.Cleanup(srv.Close) // Not defer: the subtests outlive this function.

	for _, tt := range []struct {
		name string
		page Page
		want string
	}{
		{"right status", Page{URL: "/ok", Status: 200}, ""},
		{"right text", Page{URL: "/ok", Status: 200, Contains: "Lead: s3cr3t"}, ""},
		{"text that HTML escapes", Page{URL: "/ok", Status: 200, Contains: "O'Brien & Co"}, ""},
		{"text as it is written", Page{URL: "/ok", Status: 200, Contains: "O&#39;Brien"}, ""},
		{"headers", Page{URL: "/host", Status: 200, Contains: "host=app.example header=https", Headers: map[string]string{"host": "app.example", "X-Forwarded-Proto": "https"}}, ""},
		{"redirect as an answer", Page{URL: "/moved", Status: 302}, ""},
		{"ready after a while", Page{URL: "/slow", Status: 200}, ""},
		{"wrong text", Page{URL: "/ok", Status: 200, Contains: "s3cr3t-other"}, "does not contain the expected text"},
		{"error page", Page{URL: "/broken", Status: 200}, "got status 500, want 200"},
		{"error page with the right text", Page{URL: "/broken", Status: 200, Contains: "s3cr3t"}, "got status 500, want 200"},
		{"redirect to a login", Page{URL: "/moved", Status: 200}, "got status 302, want 200"},
		{"page breaks off", Page{URL: "/cut", Status: 200, Contains: "other"}, "the page broke off"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.page.URL = srv.URL + tt.page.URL
			got := ask(t, Request{Pages: []Page{tt.page}, RetryFor: 2 * time.Second}).Pages[0]
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}

	refused := "nothing is listening on that port"
	if runtime.GOOS == "windows" {
		// Windows has its own error for this. The probe only runs on Linux.
		refused = "the connection failed"
	}
	for url, want := range map[string]string{
		"http://127.0.0.1:1/s3cr3t":          refused,
		"http://no-such-host.invalid/s3cr3t": "no such service",
		"http://[bad/s3cr3t":                 "address of the page is not usable",
	} {
		if got := ask(t, Request{Pages: []Page{{URL: url, Status: 200}}}).Pages[0]; !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", url, got, want)
		}
	}
}

func TestRunRefusesAnUnknownRequest(t *testing.T) {
	for _, in := range []string{"", "{", `{"Teleport":true}`} {
		if err := Run(context.Background(), strings.NewReader(in), &bytes.Buffer{}); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}

func TestRoutesOut(t *testing.T) {
	const head = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	const own = "eth0\t000015AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	for name, tt := range map[string]struct {
		table, want string
		fails       bool
	}{
		"sealed":          {head + own, "", false},
		"default route":   {head + "eth0\t00000000\t010012AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" + own, "gateway", false},
		"route elsewhere": {head + own + "eth0\t0000000A\t010015AC\t0003\t0\t0\t0\t000000FF\t0\t0\t0\n", "gateway", false},
		"second network":  {head + own + "eth1\t000016AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n", "second network", false},
		"no network":      {head, "", true},
		"empty":           {"", "", true},
		"not a table":     {head + "garbage\n", "", true},
		"not numbers":     {head + "eth0 x y 0 0 0 0 0\n", "", true},
	} {
		got, err := routesOut(tt.table)
		if (err != nil) != tt.fails {
			t.Errorf("%s: error %v", name, err)
		}
		if tt.want == "" && len(got) > 0 || !strings.Contains(strings.Join(got, " "), tt.want) {
			t.Errorf("%s: got %q, want %q", name, got, tt.want)
		}
	}
}
