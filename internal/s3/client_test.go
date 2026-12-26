package s3

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var mod = time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)

func TestHeadAndDownload(t *testing.T) {
	f, srv := newFakeS3(t)
	// A key with characters that must be encoded consistently on the wire
	// and in the signature.
	key := "trace/daily backup+v2 ü.db"
	data := bytes.Repeat([]byte("x"), 5000)
	f.put(key, data, mod)
	c := f.client(t, srv)
	ctx := context.Background()

	obj, err := c.Head(ctx, f.bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != 5000 || obj.ETag == "" || !obj.LastModified.Equal(mod) {
		t.Fatalf("unexpected object: %+v", obj)
	}

	var buf bytes.Buffer
	n, err := c.Download(ctx, f.bucket, obj, &buf, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5000 || !bytes.Equal(buf.Bytes(), data) {
		t.Fatalf("downloaded %d bytes, want 5000 identical bytes", n)
	}
	last := f.requests[len(f.requests)-1]
	if last.Header.Get("If-Match") != obj.ETag {
		t.Error("download must be pinned to the ETag with If-Match")
	}
	for _, r := range f.requests {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			t.Errorf("client sent %s; only GET and HEAD are allowed", r.Method)
		}
	}
}

func TestHeadErrors(t *testing.T) {
	f, srv := newFakeS3(t)
	f.status["locked.db"] = http.StatusForbidden
	c := f.client(t, srv)
	ctx := context.Background()

	if _, err := c.Head(ctx, f.bucket, "missing.db"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing object: got %v, want ErrNotFound", err)
	}
	_, err := c.Head(ctx, f.bucket, "locked.db")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("403 must be an error that is not ErrNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "check the keys") {
		t.Errorf("unhelpful 403 error: %v", err)
	}
	if strings.Contains(err.Error(), "details that may echo") {
		t.Error("S3 error messages must not be copied into errors")
	}
	// HEAD responses have no body, so only a listing can tell a missing
	// bucket from a missing object.
	if _, err := c.List(ctx, "other-bucket", ""); err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "bucket not found") {
		t.Errorf("missing bucket must not look like a missing object: %v", err)
	}
}

func TestWrongSecretIsRejected(t *testing.T) {
	f, srv := newFakeS3(t)
	f.put("a.db", []byte("data"), mod)
	c, err := New(Config{Endpoint: srv.URL, Region: f.region, PathStyle: true,
		Credentials: Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "wrong-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Head(context.Background(), f.bucket, "a.db")
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a bad signature must fail, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong-secret") {
		t.Fatal("secret leaked into an error")
	}
}

func TestDownloadFailures(t *testing.T) {
	f, srv := newFakeS3(t)
	f.put("a.db", bytes.Repeat([]byte("a"), 100), mod)
	f.put("short.db", bytes.Repeat([]byte("s"), 100), mod)
	f.shortBody["short.db"] = true
	c := f.client(t, srv)
	ctx := context.Background()

	obj, _ := c.Head(ctx, f.bucket, "a.db")

	t.Run("too large", func(t *testing.T) {
		_, err := c.Download(ctx, f.bucket, obj, &bytes.Buffer{}, 99)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("got %v, want ErrTooLarge", err)
		}
	})
	t.Run("changed since listed", func(t *testing.T) {
		f.put("a.db", bytes.Repeat([]byte("b"), 100), mod.Add(time.Hour))
		_, err := c.Download(ctx, f.bucket, obj, &bytes.Buffer{}, 1000)
		if err == nil || !strings.Contains(err.Error(), "changed while") {
			t.Fatalf("got %v, want a changed-object error", err)
		}
	})
	t.Run("short body", func(t *testing.T) {
		s, _ := c.Head(ctx, f.bucket, "short.db")
		_, err := c.Download(ctx, f.bucket, s, &bytes.Buffer{}, 1000)
		if err == nil {
			t.Fatal("a truncated download must fail")
		}
	})
}

func TestListPaginates(t *testing.T) {
	f, srv := newFakeS3(t)
	for i, k := range []string{"trace/a.db", "trace/b.db", "trace/c.db", "trace/d.db", "trace/e.db", "other/x.db"} {
		f.put(k, []byte("x"), mod.Add(time.Duration(i)*time.Hour))
	}
	c := f.client(t, srv)
	objs, err := c.List(context.Background(), f.bucket, "trace/")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 5 {
		t.Fatalf("got %d objects across pages, want 5", len(objs))
	}
	for _, o := range objs {
		if !strings.HasPrefix(o.Key, "trace/") || o.ETag == "" || o.LastModified.IsZero() {
			t.Errorf("bad object %+v", o)
		}
	}
}

// A page that is not a listing must not count as an empty one: the newest
// backup may have been on it.
func TestListRefusesOtherAnswers(t *testing.T) {
	const first = `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>t</NextContinuationToken>` +
		`<Contents><Key>old.db</Key><LastModified>2026-12-01T00:00:00Z</LastModified><Size>1</Size></Contents></ListBucketResult>`
	const ns = `<?xml version="1.0"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated></ListBucketResult>`
	for _, tt := range []struct {
		name, second string
		ok           bool
	}{
		{"a listing", ns, true},
		{"an error with status 200", `<Error><Code>InternalError</Code></Error>`, false},
		{"a web page", `<html><body>Sign in</body></html>`, false},
		{"nothing", "", false},
		{"cut off", ns[:len(ns)-10], false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newFakeS3(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("continuation-token") == "" {
					_, _ = w.Write([]byte(first))
					return
				}
				_, _ = w.Write([]byte(tt.second))
			}))
			defer srv.Close()
			objs, err := f.client(t, srv).List(context.Background(), f.bucket, "")
			if tt.ok != (err == nil) || tt.ok && len(objs) != 1 {
				t.Fatalf("got %v, %v", objs, err)
			}
		})
	}
}

func TestRedirectRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c, err := New(Config{Endpoint: srv.URL, Region: "r", PathStyle: true, Credentials: Credentials{AccessKeyID: "a", SecretAccessKey: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Head(context.Background(), "b", "k"); err == nil || !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("redirects must be refused, got %v", err)
	}
}

func TestNewChecksEndpoint(t *testing.T) {
	creds := Credentials{AccessKeyID: "a", SecretAccessKey: "b"}
	ok := []string{"https://x.r2.cloudflarestorage.com", "https://s3.example.com:8443", "http://localhost:9000", "http://127.0.0.1:9000", "http://[::1]:9000", ""}
	for _, e := range ok {
		if _, err := New(Config{Endpoint: e, Region: "auto", Credentials: creds}); err != nil {
			t.Errorf("%q should be accepted: %v", e, err)
		}
	}
	bad := []string{"http://s3.example.com", "ftp://x", "https://x/path", "https://user:pw@x", "https://x?y=1", "not a url"}
	for _, e := range bad {
		if _, err := New(Config{Endpoint: e, Region: "auto", Credentials: creds}); err == nil {
			t.Errorf("%q should be refused", e)
		}
	}
	if _, err := New(Config{Region: "auto"}); err == nil {
		t.Error("missing credentials should be refused")
	}
	if _, err := New(Config{Credentials: creds}); err == nil {
		t.Error("missing region should be refused")
	}
}

func TestObjectURL(t *testing.T) {
	creds := Credentials{AccessKeyID: "a", SecretAccessKey: "b"}
	aws, _ := New(Config{Region: "eu-west-1", Credentials: creds})
	if got := aws.objectURL("bkt", "a b/c.db").String(); got != "https://bkt.s3.eu-west-1.amazonaws.com/a%20b/c.db" {
		t.Errorf("virtual-hosted URL: %s", got)
	}
	r2, _ := New(Config{Endpoint: "https://acc.r2.cloudflarestorage.com", Region: "auto", PathStyle: true, Credentials: creds})
	u := r2.objectURL("bkt", "a b/c.db")
	if got := u.String(); got != "https://acc.r2.cloudflarestorage.com/bkt/a%20b/c.db" {
		t.Errorf("path-style URL: %s", got)
	}
	if u2, _ := url.Parse(u.String()); u2.EscapedPath() != u.EscapedPath() {
		t.Error("path encoding is not stable")
	}
}

func TestMatchKey(t *testing.T) {
	tests := []struct {
		prefix, pattern, key string
		want                 bool
	}{
		{"trace/", "*.db", "trace/2026-12-21.db", true},
		{"trace/", "*.db", "trace/2026-12-21.db-wal", false},
		{"trace/", "*.db", "trace/sub/x.db", false},
		{"trace/", "*.db", "trace/x.sha256", false},
		{"", "backup-*.db", "backup-1.db", true},
	}
	for _, tt := range tests {
		if got := MatchKey(tt.prefix, tt.pattern, tt.key); got != tt.want {
			t.Errorf("MatchKey(%q, %q, %q) = %v", tt.prefix, tt.pattern, tt.key, got)
		}
	}
}
