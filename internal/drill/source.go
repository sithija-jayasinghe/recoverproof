package drill

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// sqliteMagic is the first 16 bytes of every SQLite database file.
var sqliteMagic = []byte("SQLite format 3\x00")

// sqliteHeaderSize is the size of the SQLite file header. A smaller file
// cannot be a database.
const sqliteHeaderSize = 100

// sidecars are files SQLite keeps next to a database. If one exists beside a
// backup, the main file alone may be missing changes or be mid-transaction.
var sidecars = []string{"-wal", "-journal"}

// backupFile describes the backup on disk before it is copied. The path is the
// file itself: links are followed once, so every step reads the same file even
// if a link such as latest.db is moved during the drill.
type backupFile struct {
	path    string
	size    int64
	modTime time.Time
}

// statBackup checks that path is a regular, non-empty file.
func statBackup(path string) (backupFile, error) {
	var fi os.FileInfo
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		fi, err = os.Stat(real)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return backupFile{}, fmt.Errorf("backup file not found: %s", path)
		}
		return backupFile{}, fmt.Errorf("cannot read backup file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return backupFile{}, fmt.Errorf("backup is not a regular file: %s", path)
	}
	if fi.Size() < sqliteHeaderSize {
		return backupFile{}, fmt.Errorf("backup is %d bytes, too small to be a SQLite database", fi.Size())
	}
	return backupFile{path: real, size: fi.Size(), modTime: fi.ModTime()}, nil
}

// checkHeader checks the file starts with the SQLite magic string.
func checkHeader(path string) error {
	f, err := os.Open(path) // #nosec G304 -- the backup path comes from the user's config.
	if err != nil {
		return fmt.Errorf("cannot open backup: %w", err)
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(sqliteMagic))
	if _, err := io.ReadFull(f, head); err != nil {
		return fmt.Errorf("cannot read header: %w", err)
	}
	if !bytes.Equal(head, sqliteMagic) {
		return errors.New("file does not start with the SQLite header; it is not a SQLite database or it is encrypted or compressed")
	}
	return nil
}

// checkSidecars fails if a -wal or -journal file sits beside the backup. If
// the configured path is a link, SQLite keeps those files beside the real
// file, but a copied set may have them beside the link, so both are checked.
func checkSidecars(configured, real string) error {
	for _, suffix := range sidecars {
		for _, p := range []string{real + suffix, configured + suffix} {
			if err := checkNoSidecar(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkNoSidecar(p string) error {
	_, err := os.Lstat(p)
	switch {
	case err == nil:
		return fmt.Errorf("found %s next to the backup; the main file alone may be missing recent changes (checkpoint the database before backing it up, or back up with the sqlite3 .backup command or VACUUM INTO)", filepath.Base(p))
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("cannot check for %s: %w", filepath.Base(p), err)
	}
	return nil
}

// copyResult is the sandbox copy of a backup.
type copyResult struct {
	path   string
	size   int64
	sha256 string
}

// copyToSandbox copies the backup into dir, hashing it on the way. The
// original is opened read-only and never handed to SQLite.
func copyToSandbox(ctx context.Context, src backupFile, dir string) (copyResult, error) {
	in, err := os.Open(src.path) // #nosec G304 -- the backup path comes from the user's config.
	if err != nil {
		return copyResult{}, fmt.Errorf("cannot open backup: %w", err)
	}
	defer func() { _ = in.Close() }()

	dst := filepath.Join(dir, "restored.db")
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- dst is inside our own temp dir.
	if err != nil {
		return copyResult{}, fmt.Errorf("cannot create sandbox copy: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), &ctxReader{ctx: ctx, r: in})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return copyResult{}, fmt.Errorf("copy failed: %w", err)
	}
	if n != src.size {
		return copyResult{}, fmt.Errorf("backup changed while it was copied (expected %d bytes, copied %d)", src.size, n)
	}
	return copyResult{path: dst, size: n, sha256: hex.EncodeToString(h.Sum(nil))}, nil
}

// ctxReader stops a long copy when the drill times out.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
