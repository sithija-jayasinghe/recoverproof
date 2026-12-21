// Package s3 is a small, read-only client for S3-compatible storage (AWS S3,
// Cloudflare R2, Backblaze B2, MinIO and others).
//
// It only lists, inspects (HEAD) and downloads (GET) objects. There is no
// code that uploads, changes or deletes anything.
package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Credentials are the keys used to sign requests.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	// SessionToken is set for temporary credentials only.
	SessionToken string
}

const (
	algorithm = "AWS4-HMAC-SHA256"
	service   = "s3"
	// emptyHash is the SHA-256 of an empty body. Every request this client
	// sends has an empty body.
	emptyHash  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	amzDateFmt = "20060102T150405Z"
	dateFmt    = "20060102"
)

// sign adds AWS Signature Version 4 headers to req, which must have an empty
// body. Host, Range and every x-amz-* header are signed.
func sign(req *http.Request, creds Credentials, region string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format(amzDateFmt)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", emptyHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}

	headers, signed := canonicalHeaders(req)
	canonical := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		canonicalQuery(req.URL.Query()),
		headers,
		signed,
		emptyHash,
	}, "\n")

	scope := strings.Join([]string{now.Format(dateFmt), region, service, "aws4_request"}, "/")
	toSign := strings.Join([]string{algorithm, amzDate, scope, hashHex(canonical)}, "\n")

	key := signingKey(creds.SecretAccessKey, now.Format(dateFmt), region)
	signature := hex.EncodeToString(hmacSHA256(key, toSign))

	req.Header.Set("Authorization", algorithm+
		" Credential="+creds.AccessKeyID+"/"+scope+
		",SignedHeaders="+signed+
		",Signature="+signature)
}

// canonicalHeaders returns the canonical header block (one "name:value\n"
// line per header) and the signed header list: host, range and every x-amz-*
// header, lower-cased and sorted.
func canonicalHeaders(req *http.Request) (block, signed string) {
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	vals := map[string]string{"host": strings.TrimSpace(host)}
	for name, v := range req.Header {
		lname := strings.ToLower(name)
		if strings.HasPrefix(lname, "x-amz-") || lname == "range" {
			vals[lname] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := make([]string, 0, len(vals))
	for n := range vals {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(':')
		b.WriteString(vals[n])
		b.WriteByte('\n')
	}
	// Each header line ends in a newline, including the last, so the
	// canonical request has a blank line before the signed header list.
	return b.String(), strings.Join(names, ";")
}

// canonicalQuery encodes the query string with keys sorted, the way SigV4
// requires. The same encoding must be used on the wire.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes s as SigV4 requires: unreserved characters
// (A-Z a-z 0-9 - _ . ~) stay, everything else becomes %XX in upper case.
// A slash is kept when encodeSlash is false (for object key paths).
func uriEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}

func signingKey(secret, date, region string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	return hmacSHA256(k, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func hashHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
