package s3

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The vectors below are the worked examples from AWS's documentation,
// "Signature Calculations for the Authorization Header: Transferring Payload
// in a Single Chunk" (Amazon S3 User Guide), using AWS's example keys.
// https://docs.aws.amazon.com/AmazonS3/latest/developerguide/sig-v4-header-based-auth.html
var (
	exampleCreds = Credentials{
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	exampleTime = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
)

func TestSignAWSExamples(t *testing.T) {
	tests := []struct {
		name          string
		url           string
		rangeHeader   string
		signedHeaders string
		signature     string
	}{
		{
			name:          "GET Object",
			url:           "https://examplebucket.s3.amazonaws.com/test.txt",
			rangeHeader:   "bytes=0-9",
			signedHeaders: "host;range;x-amz-content-sha256;x-amz-date",
			signature:     "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name:          "GET Bucket Lifecycle",
			url:           "https://examplebucket.s3.amazonaws.com/?lifecycle",
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name:          "Get Bucket (List Objects)",
			url:           "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J",
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tt.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.rangeHeader != "" {
				req.Header.Set("Range", tt.rangeHeader)
			}
			sign(req, exampleCreds, "us-east-1", exampleTime)
			want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request," +
				"SignedHeaders=" + tt.signedHeaders + ",Signature=" + tt.signature
			if got := req.Header.Get("Authorization"); got != want {
				t.Fatalf("Authorization\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestSignSessionToken(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://b.example.com/k", nil)
	creds := exampleCreds
	creds.SessionToken = "token123"
	sign(req, creds, "auto", exampleTime)
	if req.Header.Get("X-Amz-Security-Token") != "token123" {
		t.Fatal("session token header missing")
	}
	if !strings.Contains(req.Header.Get("Authorization"), "x-amz-security-token") {
		t.Fatal("session token must be signed")
	}
}

func TestSignHostWithPort(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:9000/bucket/key", nil)
	block, _ := canonicalHeaders(req)
	if !strings.HasPrefix(block, "host:127.0.0.1:9000") {
		t.Fatalf("host must keep a non-default port: %q", block)
	}
}

func TestURIEncode(t *testing.T) {
	tests := []struct {
		in          string
		encodeSlash bool
		want        string
	}{
		{"a/b c+d=e", false, "a/b%20c%2Bd%3De"},
		{"a/b", true, "a%2Fb"},
		{"test$file.text", false, "test%24file.text"},
		{"ünï", false, "%C3%BCn%C3%AF"},
		{"AZaz09-_.~", true, "AZaz09-_.~"},
	}
	for _, tt := range tests {
		if got := uriEncode(tt.in, tt.encodeSlash); got != tt.want {
			t.Errorf("uriEncode(%q, %v) = %q, want %q", tt.in, tt.encodeSlash, got, tt.want)
		}
	}
}

func TestCanonicalQuerySortsAndEncodes(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://h/?prefix=a%2Fb&list-type=2&continuation-token=x%2By%3D", nil)
	got := canonicalQuery(req.URL.Query())
	want := "continuation-token=x%2By%3D&list-type=2&prefix=a%2Fb"
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
