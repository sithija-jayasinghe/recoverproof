// Package notify sends a drill's result to Slack or to a webhook.
//
// Webhook URLs are secrets: a Slack incoming-webhook URL is enough to post
// to the channel. URLs never appear in errors, and response bodies are never
// echoed.
package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

// Target is one place to send to.
type Target struct {
	// Kind is "slack" or "webhook".
	Kind string
	// URL is the webhook URL, read from the environment.
	URL string
}

// Sender posts results. Create it with New.
type Sender struct {
	http     *http.Client
	attempts int
	backoff  time.Duration
}

// New returns a Sender with timeouts, no redirects, and two attempts.
func New() *Sender {
	t := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &Sender{
		http: &http.Client{
			Transport: t,
			Timeout:   30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirect refused")
			},
		},
		attempts: 2,
		backoff:  2 * time.Second,
	}
}

// CheckURL accepts https URLs, and http only for this machine.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("not a valid URL")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
		return errors.New("must use https (plain http is only allowed for localhost)")
	default:
		return errors.New("must be an https URL")
	}
}

// Send posts r to t. Slack gets a short summary; a webhook gets the full
// JSON report.
func (s *Sender) Send(ctx context.Context, t Target, r *report.Report) error {
	if err := CheckURL(t.URL); err != nil {
		return err
	}
	var body []byte
	var err error
	switch t.Kind {
	case "slack":
		body, err = json.Marshal(map[string]string{"text": SlackText(r)})
	case "webhook":
		var b bytes.Buffer
		err = r.WriteJSON(&b)
		body = b.Bytes()
	default:
		return fmt.Errorf("unknown target %q", t.Kind)
	}
	if err != nil {
		return err
	}

	var last error
	for attempt := 1; attempt <= s.attempts; attempt++ {
		retry, err := s.post(ctx, t.URL, body)
		if err == nil {
			return nil
		}
		last = err
		if !retry || attempt == s.attempts {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.backoff):
		}
	}
	return last
}

// post sends one request. It reports whether a failure is worth retrying
// (network errors and 5xx responses).
func (s *Sender) post(ctx context.Context, rawURL string, body []byte) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("cannot build request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "recoverproof")
	resp, err := s.http.Do(req) // #nosec G107 -- the URL comes from the user's environment.
	if err != nil {
		return true, fmt.Errorf("request failed: %s", describe(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return false, nil
	}
	return resp.StatusCode >= 500, fmt.Errorf("server answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
}

// describe explains a transport error without the URL, which is secret.
func describe(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "host not found"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection failed (" + opErr.Op + ")"
	}
	if strings.Contains(err.Error(), "redirect refused") {
		return "redirect refused"
	}
	return "network error"
}

// SlackText is the one-message summary sent to Slack. It holds check names
// and details, which never contain row data. Text from the config or the
// drill is escaped, so it cannot mention people (<!channel>) or add links.
func SlackText(r *report.Report) string {
	passed := 0
	for _, c := range r.Checks {
		if c.Status == report.Pass {
			passed++
		}
	}
	icon := ":white_check_mark:"
	if !r.Passed() {
		icon = ":rotating_light:"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s Recovery drill *%s*: *%s*, %d/%d checks passed", icon, slackEscape(r.Drill), r.Status, passed, len(r.Checks))
	if r.Source.Path != "" {
		fmt.Fprintf(&b, "\nBackup: `%s`", slackCode(r.Source.Path))
	}
	// Failed checks, with the name in a code span: Slack turns names such
	// as "data.sql.no ..." into links otherwise.
	var failed []string
	for _, c := range r.Checks {
		if c.Status != report.Pass {
			failed = append(failed, fmt.Sprintf("`%s`: %s", slackCode(c.Name), slackEscape(truncate(c.Detail, 300))))
		}
	}
	if len(r.Checks) == 0 {
		failed = append(failed, "no checks ran")
	}
	const maxShown = 5
	for i, line := range failed {
		if i == maxShown {
			fmt.Fprintf(&b, "\n• …and %d more", len(failed)-maxShown)
			break
		}
		fmt.Fprintf(&b, "\n• %s", line)
	}
	return b.String()
}

// slackCode prepares text for a code span: escaped, with no backtick that
// would end the span early.
func slackCode(s string) string {
	return slackEscape(strings.ReplaceAll(s, "`", "'"))
}

// slackEscape escapes the three characters Slack treats as markup.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

// truncate shortens s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
