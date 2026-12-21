package s3

import (
	"crypto/md5" // #nosec G501 -- only to make ETags in a fake server, as S3 does.
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 is a small path-style S3 server for tests. It checks every
// request's signature by signing what arrived on the wire again.
type fakeS3 struct {
	t        *testing.T
	creds    Credentials
	region   string
	bucket   string
	pageSize int

	mu      sync.Mutex
	objects map[string]fakeObject
	// status forces a response code for a key (for 403s and the like).
	status map[string]int
	// shortBody sends fewer bytes than Content-Length for a key.
	shortBody map[string]bool
	requests  []*http.Request
}

type fakeObject struct {
	data    []byte
	etag    string
	modTime time.Time
}

func newFakeS3(t *testing.T) (*fakeS3, *httptest.Server) {
	t.Helper()
	f := &fakeS3{
		t:         t,
		creds:     Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "s3cr3t-do-not-leak"},
		region:    "test-region",
		bucket:    "backups",
		pageSize:  2,
		objects:   map[string]fakeObject{},
		status:    map[string]int{},
		shortBody: map[string]bool{},
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeS3) put(key string, data []byte, mod time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := md5.Sum(data) // #nosec G401 -- fake ETag
	f.objects[key] = fakeObject{data: data, etag: `"` + hex.EncodeToString(sum[:]) + `"`, modTime: mod}
}

func (f *fakeS3) client(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	c, err := New(Config{Endpoint: srv.URL, Region: f.region, PathStyle: true, Credentials: f.creds})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Clone(r.Context()))
	f.mu.Unlock()

	if !f.signatureOK(r) {
		writeError(w, http.StatusForbidden, "SignatureDoesNotMatch")
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	if parts[0] != f.bucket {
		writeError(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	key := ""
	if len(parts) == 2 {
		key = parts[1]
	}
	if key == "" && r.URL.Query().Get("list-type") == "2" {
		f.list(w, r)
		return
	}
	f.mu.Lock()
	code, forced := f.status[key]
	obj, ok := f.objects[key]
	short := f.shortBody[key]
	f.mu.Unlock()
	if forced {
		writeError(w, code, "Forced")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	if m := r.Header.Get("If-Match"); m != "" && m != obj.etag {
		writeError(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	}
	w.Header().Set("ETag", obj.etag)
	w.Header().Set("Last-Modified", obj.modTime.UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.Itoa(len(obj.data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		body := obj.data
		if short {
			body = body[:len(body)/2]
		}
		_, _ = w.Write(body)
	}
}

func (f *fakeS3) list(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	f.mu.Lock()
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	start := 0
	if tok := r.URL.Query().Get("continuation-token"); tok != "" {
		start, _ = strconv.Atoi(strings.TrimPrefix(tok, "page+"))
	}
	end := min(start+f.pageSize, len(keys))
	type content struct {
		Key          string
		LastModified string
		ETag         string
		Size         int
	}
	res := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []content
	}{}
	for _, k := range keys[start:end] {
		o := f.objects[k]
		res.Contents = append(res.Contents, content{k, o.modTime.UTC().Format(time.RFC3339), o.etag, len(o.data)})
	}
	f.mu.Unlock()
	if end < len(keys) {
		res.IsTruncated = true
		// A token with characters that must be encoded.
		res.NextContinuationToken = fmt.Sprintf("page+%d", end)
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(res)
}

// signatureOK signs a copy of the request as it arrived and compares.
func (f *fakeS3) signatureOK(r *http.Request) bool {
	date, err := time.Parse(amzDateFmt, r.Header.Get("X-Amz-Date"))
	if err != nil {
		return false
	}
	u, err := url.Parse("http://" + r.Host + r.RequestURI)
	if err != nil {
		return false
	}
	cp, _ := http.NewRequest(r.Method, u.String(), nil)
	cp.Host = r.Host
	if v := r.Header.Get("Range"); v != "" {
		cp.Header.Set("Range", v)
	}
	sign(cp, f.creds, f.region, date)
	return cp.Header.Get("Authorization") == r.Header.Get("Authorization")
}

func writeError(w http.ResponseWriter, code int, s3code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code><Message>details that may echo the request</Message></Error>", s3code)
}
