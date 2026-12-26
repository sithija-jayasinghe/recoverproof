package drill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// Environment variables that hold S3 credentials. These are the standard
// AWS names, which R2, B2 and MinIO tools also use.
const (
	envAccessKey    = "AWS_ACCESS_KEY_ID"     // #nosec G101 -- a variable name, not a credential.
	envSecretKey    = "AWS_SECRET_ACCESS_KEY" // #nosec G101 -- a variable name, not a credential.
	envSessionToken = "AWS_SESSION_TOKEN"     // #nosec G101 -- a variable name, not a credential.
)

// prepareS3 prechecks a backup in S3-compatible storage and returns how to
// download it. Only list, HEAD and GET requests are made.
func (d *run) prepareS3(ctx context.Context) fetchFunc {
	src := d.cfg.Source.S3
	var client *s3.Client
	var obj s3.Object

	ok := d.step("precheck.credentials", "precheck", func() error {
		var err error
		client, err = newS3Client(src, d.opt.Getenv)
		return err
	}) &&
		d.stepNote("precheck.object", "precheck", func() (string, error) {
			var note string
			var err error
			obj, note, err = findObject(ctx, client, src)
			if err != nil {
				return "", err
			}
			d.r.Source.Path = "s3://" + src.Bucket + "/" + obj.Key
			d.r.Source.SizeBytes = obj.Size
			d.r.Source.ETag = obj.ETag
			if !obj.LastModified.IsZero() {
				d.r.Source.ModifiedAt = obj.LastModified.UTC().Format(report.TimeFormat)
			}
			if obj.Size < sqliteHeaderSize {
				return "", fmt.Errorf("%s is %d bytes, too small to be a SQLite database", obj.Key, obj.Size)
			}
			if obj.Size > int64(src.MaxSize) {
				return "", fmt.Errorf("%s is %d bytes, more than max_size (%d)", obj.Key, obj.Size, int64(src.MaxSize))
			}
			return note, nil
		}) &&
		d.step("precheck.sidecar_files", "precheck", func() error {
			return checkS3Sidecars(ctx, client, src.Bucket, obj.Key)
		})
	if !ok {
		return nil
	}

	return func(dir string) (copyResult, bool) {
		var cp copyResult
		ok := d.step("restore.download", "restore", func() error {
			var err error
			cp, err = downloadToSandbox(ctx, client, src, obj, dir)
			if err == nil {
				d.r.Source.SHA256 = cp.sha256
			}
			return err
		}) &&
			d.step("restore.sqlite_header", "restore", func() error { return checkHeader(cp.path) })
		return cp, ok
	}
}

// newS3Client is a client for src with the credentials in the environment.
func newS3Client(src *config.S3Source, getenv func(string) string) (*s3.Client, error) {
	creds := s3.Credentials{
		AccessKeyID:     getenv(envAccessKey),
		SecretAccessKey: getenv(envSecretKey),
		SessionToken:    getenv(envSessionToken),
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return nil, fmt.Errorf("set %s and %s in the environment (use a read-only key)", envAccessKey, envSecretKey)
	}
	return s3.New(s3.Config{
		Endpoint:    src.Endpoint,
		Region:      src.Region,
		PathStyle:   src.PathStyleEnabled(),
		Credentials: creds,
	})
}

// findObject resolves the configured key, or the newest object under the
// prefix whose name matches the pattern.
func findObject(ctx context.Context, c *s3.Client, src *config.S3Source) (s3.Object, string, error) {
	if src.Key != "" {
		obj, err := c.Head(ctx, src.Bucket, src.Key)
		if errors.Is(err, s3.ErrNotFound) {
			return s3.Object{}, "", fmt.Errorf("backup object not found: s3://%s/%s", src.Bucket, src.Key)
		}
		return obj, "", err
	}
	all, err := c.List(ctx, src.Bucket, src.Prefix)
	if err != nil {
		return s3.Object{}, "", err
	}
	var matches []s3.Object
	for _, o := range all {
		if s3.MatchKey(src.Prefix, src.Pattern, o.Key) {
			matches = append(matches, o)
		}
	}
	if len(matches) == 0 {
		return s3.Object{}, "", fmt.Errorf("no object under s3://%s/%s matches %q (%d object(s) listed)", src.Bucket, src.Prefix, src.Pattern, len(all))
	}
	// Without its date, a newer backup would look like the oldest one.
	for _, o := range matches {
		if len(matches) > 1 && o.LastModified.IsZero() {
			return s3.Object{}, "", fmt.Errorf("cannot tell which backup is the newest: the storage gave no usable date for %s", o.Key)
		}
	}
	// Newest first; on a tie, the greatest key.
	sort.Slice(matches, func(i, j int) bool {
		if !matches[i].LastModified.Equal(matches[j].LastModified) {
			return matches[i].LastModified.After(matches[j].LastModified)
		}
		return matches[i].Key > matches[j].Key
	})
	return matches[0], fmt.Sprintf("picked %s, the newest of %d matching object(s)", matches[0].Key, len(matches)), nil
}

// checkS3Sidecars fails if a -wal or -journal object sits beside the backup.
// Only a clean "not found" counts as absent: a 403 (common when the key may
// not list the bucket) is a failure, not a pass.
func checkS3Sidecars(ctx context.Context, c *s3.Client, bucket, key string) error {
	for _, suffix := range sidecars {
		_, err := c.Head(ctx, bucket, key+suffix)
		switch {
		case errors.Is(err, s3.ErrNotFound):
			continue
		case err == nil:
			return fmt.Errorf("found %s%s next to the backup; the main file alone may be missing recent changes (checkpoint the database before backing it up, or back up with the sqlite3 .backup command or VACUUM INTO)", filepath.Base(key), suffix)
		default:
			return fmt.Errorf("cannot check for %s%s: %w", filepath.Base(key), suffix, err)
		}
	}
	return nil
}

// downloadToSandbox downloads obj into dir, hashing it on the way.
func downloadToSandbox(ctx context.Context, c *s3.Client, src *config.S3Source, obj s3.Object, dir string) (copyResult, error) {
	dst := filepath.Join(dir, "restored.db")
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- dst is inside our own temp dir.
	if err != nil {
		return copyResult{}, fmt.Errorf("cannot create sandbox copy: %w", err)
	}
	h := sha256.New()
	n, err := c.Download(ctx, src.Bucket, obj, io.MultiWriter(out, h), int64(src.MaxSize))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return copyResult{}, err
	}
	return copyResult{path: dst, size: n, sha256: hex.EncodeToString(h.Sum(nil))}, nil
}
