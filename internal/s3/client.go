package s3

import (
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound means the object does not exist (S3 returned 404).
var ErrNotFound = errors.New("object not found")

// ErrTooLarge means the object is bigger than the allowed maximum.
var ErrTooLarge = errors.New("object is larger than the allowed maximum size")

// Object describes a stored object.
type Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// Config sets up a Client.
type Config struct {
	// Endpoint is the service URL, such as
	// https://<account>.r2.cloudflarestorage.com. Empty means AWS S3 in
	// Region.
	Endpoint string
	Region   string
	// PathStyle puts the bucket in the path (endpoint/bucket/key) instead
	// of the host name (bucket.endpoint/key).
	PathStyle   bool
	Credentials Credentials
}

// Client is a read-only S3 client: it can list, inspect and download.
type Client struct {
	base      *url.URL
	region    string
	pathStyle bool
	creds     Credentials
	http      *http.Client
	now       func() time.Time
}

// New checks cfg and returns a client. Plain http is refused unless the host
// is this machine (for local test servers).
func New(cfg Config) (*Client, error) {
	if cfg.Region == "" {
		return nil, errors.New("s3: region is required")
	}
	if cfg.Credentials.AccessKeyID == "" || cfg.Credentials.SecretAccessKey == "" {
		return nil, errors.New("s3: access key ID and secret access key are required")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("s3: invalid endpoint: %w", err)
	}
	if err := CheckEndpoint(base); err != nil {
		return nil, err
	}
	return &Client{
		base:      base,
		region:    cfg.Region,
		pathStyle: cfg.PathStyle,
		creds:     cfg.Credentials,
		http:      newHTTPClient(),
		now:       time.Now,
	}, nil
}

// CheckEndpoint accepts https endpoints, and http only for this machine.
func CheckEndpoint(u *url.URL) error {
	if u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return errors.New("s3: endpoint must be a plain URL such as https://host or https://host:port")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopback(u.Hostname()) {
			return nil
		}
		return errors.New("s3: endpoint must use https (plain http is only allowed for localhost)")
	default:
		return fmt.Errorf("s3: endpoint scheme %q is not supported, use https", u.Scheme)
	}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func newHTTPClient() *http.Client {
	t := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: t,
		// A redirect usually means the wrong region or endpoint, and
		// following one would send signed requests to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("s3: redirect refused (check the region and endpoint)")
		},
	}
}

// objectURL returns the URL for key in bucket. An empty key gives the
// bucket URL.
func (c *Client) objectURL(bucket, key string) *url.URL {
	u := *c.base
	p := "/" + uriEncode(key, false)
	if c.pathStyle {
		p = "/" + uriEncode(bucket, true) + p
	} else {
		u.Host = bucket + "." + u.Host
	}
	decoded, _ := url.PathUnescape(p)
	u.Path = decoded
	u.RawPath = p
	return &u
}

func (c *Client) do(ctx context.Context, method string, u *url.URL, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	// Ask for the stored bytes as they are. Otherwise Go asks for gzip and
	// unpacks it, and the size would no longer match the object.
	req.Header.Set("Accept-Encoding", "identity")
	sign(req, c.creds, c.region, c.now())
	resp, err := c.http.Do(req) // #nosec G107 -- the URL is built from the configured endpoint.
	if err != nil {
		return nil, fmt.Errorf("s3: %s request failed: %w", method, redact(err))
	}
	return resp, nil
}

// Head returns an object's size, ETag and modification time. A missing
// object gives ErrNotFound; any other failure (including 403) is an error.
func (c *Client) Head(ctx context.Context, bucket, key string) (Object, error) {
	resp, err := c.do(ctx, http.MethodHead, c.objectURL(bucket, key), nil)
	if err != nil {
		return Object{}, err
	}
	defer drain(resp)
	if resp.StatusCode != http.StatusOK {
		return Object{}, statusError("HEAD", key, resp)
	}
	size, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	if err != nil || size < 0 {
		return Object{}, fmt.Errorf("s3: HEAD %s: missing or invalid Content-Length", key)
	}
	lm, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return Object{Key: key, Size: size, ETag: resp.Header.Get("ETag"), LastModified: lm.UTC()}, nil
}

// Download writes obj to w and returns the bytes written. The request is
// pinned to obj's ETag, so an object replaced since it was listed fails
// instead of mixing versions. More than maxSize bytes gives ErrTooLarge.
func (c *Client) Download(ctx context.Context, bucket string, obj Object, w io.Writer, maxSize int64) (int64, error) {
	if obj.Size > maxSize {
		return 0, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, obj.Size, maxSize)
	}
	h := http.Header{}
	if obj.ETag != "" {
		h.Set("If-Match", obj.ETag)
	}
	resp, err := c.do(ctx, http.MethodGet, c.objectURL(bucket, obj.Key), h)
	if err != nil {
		return 0, err
	}
	defer drain(resp)
	if resp.StatusCode == http.StatusPreconditionFailed {
		return 0, fmt.Errorf("s3: %s changed while it was being downloaded", obj.Key)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, statusError("GET", obj.Key, resp)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != obj.Size {
		return 0, fmt.Errorf("s3: %s: server sent %d bytes, expected %d", obj.Key, resp.ContentLength, obj.Size)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return n, fmt.Errorf("s3: download of %s failed: %w", obj.Key, redact(err))
	}
	if n > maxSize {
		return n, fmt.Errorf("%w: limit %d", ErrTooLarge, maxSize)
	}
	if n != obj.Size {
		return n, fmt.Errorf("s3: %s: downloaded %d bytes, expected %d", obj.Key, n, obj.Size)
	}
	return n, nil
}

// maxListPages stops a listing that never ends (1000 keys per page).
const maxListPages = 10000

// List returns every object under prefix, following continuation tokens. An
// object whose date cannot be read has a zero LastModified. An answer that is
// not a listing is an error: read as an empty page, it would hide the objects
// that should have been on it.
func (c *Client) List(ctx context.Context, bucket, prefix string) ([]Object, error) {
	var out []Object
	token := ""
	for page := 0; page < maxListPages; page++ {
		u := c.objectURL(bucket, "")
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		u.RawQuery = canonicalQuery(q)
		resp, err := c.do(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			err := statusError("LIST", prefix, resp)
			drain(resp)
			return nil, err
		}
		var res listResult
		err = xml.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&res)
		drain(resp)
		if err != nil {
			return nil, fmt.Errorf("s3: cannot read listing: %w", err)
		}
		for _, o := range res.Contents {
			lm, _ := time.Parse(time.RFC3339, o.LastModified)
			out = append(out, Object{Key: o.Key, Size: o.Size, ETag: o.ETag, LastModified: lm.UTC()})
		}
		if !res.IsTruncated {
			return out, nil
		}
		if res.NextContinuationToken == "" || res.NextContinuationToken == token {
			return nil, errors.New("s3: listing is truncated but has no new continuation token")
		}
		token = res.NextContinuationToken
	}
	return nil, fmt.Errorf("s3: listing has more than %d pages", maxListPages)
}

type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
	} `xml:"Contents"`
}

// statusError turns a non-200 response into an error. The S3 error code is
// included; the message is not (it can echo request details).
func statusError(op, key string, resp *http.Response) error {
	if resp.StatusCode == http.StatusNotFound {
		var e struct {
			Code string `xml:"Code"`
		}
		_ = xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
		if e.Code == "NoSuchBucket" {
			return errors.New("s3: bucket not found")
		}
		return fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	var e struct {
		Code string `xml:"Code"`
	}
	_ = xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
	hint := ""
	switch resp.StatusCode {
	case http.StatusForbidden:
		hint = " (check the keys, and that they may read this bucket)"
	case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusBadRequest:
		hint = " (check the region and endpoint)"
	}
	code := e.Code
	if code == "" {
		code = http.StatusText(resp.StatusCode)
	}
	return fmt.Errorf("s3: %s %s: %d %s%s", op, key, resp.StatusCode, code, hint)
}

// redact removes any URL query from transport errors.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.RawQuery = ""
			return &url.Error{Op: ue.Op, URL: u.String(), Err: ue.Err}
		}
	}
	return err
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
}

// MatchKey reports whether the part of key after prefix matches the glob
// pattern (path.Match syntax, where * does not cross a slash).
func MatchKey(prefix, pattern, key string) bool {
	rest := strings.TrimPrefix(key, prefix)
	ok, err := path.Match(pattern, rest)
	return err == nil && ok
}
