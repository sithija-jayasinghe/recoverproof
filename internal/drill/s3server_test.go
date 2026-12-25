package drill

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// s3Server is a real S3 server (VersityGW) with a user that may only read
// the bucket testBucket. Set RECOVERPROOF_TEST_S3_SERVER to its path. CI also
// sets RECOVERPROOF_REQUIRE_S3_SERVER, which turns a skip into a failure.
type s3Server struct {
	url, rootKey, readKey string
}

func random(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func startS3Server(t *testing.T) *s3Server {
	t.Helper()
	bin := os.Getenv("RECOVERPROOF_TEST_S3_SERVER")
	if bin == "" {
		if os.Getenv("RECOVERPROOF_REQUIRE_S3_SERVER") != "" {
			t.Fatal("RECOVERPROOF_TEST_S3_SERVER is not set")
		}
		t.Skip("RECOVERPROOF_TEST_S3_SERVER is not set")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	dir := t.TempDir()
	users, data := filepath.Join(dir, "users"), filepath.Join(dir, "data")
	if err := errors.Join(os.Mkdir(users, 0o700), os.Mkdir(data, 0o700)); err != nil {
		t.Fatal(err)
	}
	s := &s3Server{url: "http://" + addr, rootKey: "root:" + random(t), readKey: "reader:" + random(t)}
	rootSecret, readSecret := strings.TrimPrefix(s.rootKey, "root:"), strings.TrimPrefix(s.readKey, "reader:")
	var log bytes.Buffer
	cmd := exec.Command(bin, "--port", addr, "--health", "/healthz", "--quiet", "--iam-dir", users, "posix", data) // #nosec G204 -- only used in tests.
	cmd.Env = []string{"ROOT_ACCESS_KEY=root", "ROOT_SECRET_KEY=" + rootSecret, "HOME=" + dir}
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("the S3 server said:\n%s", log.String())
		}
	})
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get(s.url + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(end) {
			t.Fatal("the S3 server did not start")
		}
	}

	admin := exec.Command(bin, "admin", "--endpoint-url", s.url, "create-user", "--access", "reader", "--secret", readSecret, "--role", "user") // #nosec G204 -- only used in tests.
	admin.Env = []string{"ADMIN_ACCESS_KEY_ID=root", "ADMIN_SECRET_ACCESS_KEY=" + rootSecret, "HOME=" + dir}
	if out, err := admin.CombinedOutput(); err != nil {
		t.Fatalf("create the user: %v: %s", err, out)
	}
	s.send(t, s.rootKey, "PUT", "/"+testBucket, nil, "200")
	s.send(t, s.rootKey, "PUT", "/private", nil, "200")
	s.send(t, s.rootKey, "PUT", "/"+testBucket+"?policy=", []byte(`{"Version":"2012-10-17","Statement":[
		{"Effect":"Allow","Principal":{"AWS":["reader"]},"Action":["s3:GetObject"],"Resource":"arn:aws:s3:::`+testBucket+`/*"},
		{"Effect":"Allow","Principal":{"AWS":["reader"]},"Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::`+testBucket+`"}]}`), "204")
	return s
}

// send makes a request with curl, which signs it. Recoverproof's own client
// cannot write, and should not be what proves that it signs correctly.
func (s *s3Server) send(t *testing.T, key, method, path string, body []byte, want string) {
	t.Helper()
	cmd := exec.Command("curl", "--silent", "--show-error", "--max-time", "20", "--aws-sigv4", "aws:amz:us-east-1:s3", "--user", key, // #nosec G204 -- only used in tests.
		"--request", method, "--data-binary", "@-", "--header", "Content-Type: application/octet-stream", "--output", os.DevNull, "--write-out", "%{http_code}", s.url+path)
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != want {
		t.Fatalf("%s %s: got %s (%v), want %s", method, path, out, err, want)
	}
}

func (s *s3Server) env(key string) func(string) string {
	id, secret, _ := strings.Cut(key, ":")
	return envWith(map[string]string{envAccessKey: id, envSecretKey: secret})
}

func TestFilesFromARealS3Server(t *testing.T) {
	s := startS3Server(t)
	// A name that is signed wrongly if any part of it is not encoded right.
	const key, path = "media/a b/été+1=2 (x).tar.gz", "/" + testBucket + "/media/a%20b/%C3%A9t%C3%A9%2B1%3D2%20%28x%29.tar.gz"
	// Random data does not get smaller, so this needs more than one read.
	big := make([]byte, 700_000)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	good := tarGz(t, "a/bill", string(big))
	s.send(t, s.rootKey, "PUT", path, good, "200")
	s.send(t, s.rootKey, "PUT", "/private/x", good, "200")
	s.send(t, s.rootKey, "PUT", "/"+testBucket+"/cut", good[:len(good)/2], "200")
	reader := s.env(s.readKey)

	newest := filesSource(s.url, "")
	newest.Prefix, newest.Pattern = "media/a b/", "*.tar.gz"
	for _, src := range []*config.S3Source{filesSource(s.url, key), newest} {
		set, from, _, err := readFrom(t, src, reader, fileLimits)
		if err != nil {
			t.Fatal(err)
		}
		if from.Key != key || from.SHA256 != sum(string(good)) || from.LastModified.IsZero() || len(set.Files) != 1 || set.Files[0].SHA256 != sum(string(big)) {
			t.Errorf("got %+v and %d files", from, len(set.Files))
		}
	}

	private, noBucket, small := filesSource(s.url, "x"), filesSource(s.url, "x"), filesSource(s.url, key)
	private.Bucket, noBucket.Bucket, small.MaxSize = "private", "nowhere", 1000
	for _, tt := range []struct {
		name string
		src  *config.S3Source
		key  string
		want string
	}{
		{"wrong secret", filesSource(s.url, key), "reader:wrong", "403"},
		{"unknown key", filesSource(s.url, key), "nobody:wrong", "403"},
		{"another bucket", private, s.readKey, "403"},
		{"missing object", filesSource(s.url, "media/nope"), s.readKey, "not found"},
		{"missing bucket", noBucket, s.readKey, "not found"},
		{"too large", small, s.readKey, "larger than the allowed"},
		{"cut off", filesSource(s.url, "cut"), s.readKey, "cut off"},
	} {
		set, _, _, err := readFrom(t, tt.src, s.env(tt.key), fileLimits)
		if err == nil || set != nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error with %q", tt.name, err, tt.want)
		} else if _, secret, _ := strings.Cut(tt.key, ":"); strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error has the secret", tt.name)
		}
	}

	// Replaced between the check and the download.
	c, err := newS3Client(small, reader)
	if err != nil {
		t.Fatal(err)
	}
	before, err := c.Head(context.Background(), testBucket, key)
	if err != nil {
		t.Fatal(err)
	}
	s.send(t, s.rootKey, "PUT", path, tarGz(t, "a/bill", "another"), "200")
	if _, err := c.Download(context.Background(), testBucket, before, io.Discard, 1<<20); err == nil || errors.Is(err, s3.ErrNotFound) || !strings.Contains(err.Error(), "changed while") {
		t.Errorf("a replaced object: got %v", err)
	}
	// The key that all this worked with can only read.
	// The body is small, because the server hangs up without reading it all.
	s.send(t, s.readKey, "PUT", "/"+testBucket+"/new", []byte("x"), "403")
	s.send(t, s.readKey, "DELETE", path, nil, "403")
}

// The database comes from the same kind of place, through the whole drill.
func TestDrillFromARealS3Server(t *testing.T) {
	s := startS3Server(t)
	s.send(t, s.rootKey, "PUT", "/"+testBucket+"/trace/backup.db", dbBytes(t), "200")
	cfg := s3Config(s.url)
	cfg.Source.S3.Region = "us-east-1"
	if r, _ := runS3(t, cfg, s.env(s.readKey)); r.Status != report.Pass {
		t.Errorf("got %s: %+v", r.Status, r.Checks)
	}
	if r, _ := runS3(t, cfg, s.env("reader:wrong")); r.Status != report.Fail {
		t.Errorf("the wrong key: got %s", r.Status)
	}
}
