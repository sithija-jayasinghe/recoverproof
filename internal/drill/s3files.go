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

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// s3Archive is the object that a files backup was read from.
type s3Archive struct {
	s3.Object
	// SHA256 is of the archive itself.
	SHA256 string
	// Note says how it was picked, if there was a choice.
	Note string
}

// readS3Files downloads an archive and reads it into dir, which must exist
// and be empty. src.MaxSize is for the archive and limits are for what is in
// it. Only list, HEAD and GET requests are made.
func readS3Files(ctx context.Context, c *s3.Client, src *config.S3Source, dir string, limits files.Limits) (*files.Set, s3Archive, error) {
	var from s3Archive
	var err error
	if from.Object, from.Note, err = findObject(ctx, c, src); err != nil {
		return nil, from, err
	}
	archive, unpacked := filepath.Join(dir, "archive"), filepath.Join(dir, "files")
	if err := os.Mkdir(unpacked, 0o700); err != nil {
		return nil, from, errors.New("cannot create a folder for the files backup")
	}
	if from.SHA256, err = downloadArchive(ctx, c, src, from.Object, archive); err != nil {
		return nil, from, err
	}
	set, err := files.Read(ctx, archive, unpacked, limits)
	// The files are needed twice on this disk later, the archive never again.
	if rerr := os.Remove(archive); err == nil && rerr != nil {
		err = errors.New("cannot remove the downloaded files backup")
	}
	if err != nil {
		return nil, from, err
	}
	return set, from, nil
}

// downloadArchive downloads obj to the new file name and returns its hash.
func downloadArchive(ctx context.Context, c *s3.Client, src *config.S3Source, obj s3.Object, name string) (string, error) {
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- name is inside our own temp dir.
	if err != nil {
		return "", errors.New("cannot create a file for the files backup")
	}
	h := sha256.New()
	_, err = c.Download(ctx, src.Bucket, obj, io.MultiWriter(out, h), int64(src.MaxSize))
	if cerr := out.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("cannot store the files backup: %w", cerr)
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
