package drill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sithija-jayasinghe/recoverproof/internal/litestream"
)

// prepareLitestream finds the litestream program and returns how to restore
// the replica with it. For s3:// replicas, nothing runs without credentials.
func (d *run) prepareLitestream(ctx context.Context) fetchFunc {
	src := d.cfg.Source.Litestream
	var tool litestream.Tool
	var creds litestream.Credentials

	ok := d.stepNote("precheck.litestream", "precheck", func() (string, error) {
		var err error
		tool, err = litestream.Find(ctx, src.Binary)
		if err != nil {
			return "", err
		}
		d.r.Source.RestoreTool = tool.String()
		return tool.String(), nil
	})
	if ok && src.IsS3() {
		ok = d.step("precheck.credentials", "precheck", func() error {
			creds = litestream.Credentials{
				AccessKeyID:     d.opt.Getenv(envAccessKey),
				SecretAccessKey: d.opt.Getenv(envSecretKey),
				SessionToken:    d.opt.Getenv(envSessionToken),
			}
			if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
				return fmt.Errorf("set %s and %s in the environment (use a read-only key)", envAccessKey, envSecretKey)
			}
			return nil
		})
	}
	if !ok {
		return nil
	}

	return func(dir string) (copyResult, bool) {
		var cp copyResult
		replica := litestream.Replica{URL: src.URL, Endpoint: src.Endpoint, Region: src.Region}
		ok := d.step("restore.litestream", "restore", func() error {
			out := filepath.Join(dir, "restored.db")
			if err := tool.Restore(ctx, replica, creds, dir, out); err != nil {
				return err
			}
			var err error
			cp, err = hashFile(out, int64(src.MaxSize))
			if err != nil {
				return err
			}
			// The hash is of the restored database: Litestream's own files
			// are many objects, not one backup file.
			d.r.Source.SizeBytes = cp.size
			d.r.Source.SHA256 = cp.sha256
			return nil
		}) &&
			d.step("restore.sqlite_header", "restore", func() error { return checkHeader(cp.path) })
		return cp, ok
	}
}

// hashFile checks a restored file's size against maxSize and hashes it.
func hashFile(path string, maxSize int64) (copyResult, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return copyResult{}, fmt.Errorf("restored database missing: %w", err)
	}
	if fi.Size() > maxSize {
		return copyResult{}, fmt.Errorf("restored database is %d bytes, more than max_size (%d)", fi.Size(), maxSize)
	}
	f, err := os.Open(path) // #nosec G304 -- path is inside our own sandbox.
	if err != nil {
		return copyResult{}, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return copyResult{}, err
	}
	return copyResult{path: path, size: n, sha256: hex.EncodeToString(h.Sum(nil))}, nil
}
