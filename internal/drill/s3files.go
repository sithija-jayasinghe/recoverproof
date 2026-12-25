package drill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// readS3Files downloads the archive obj and reads it into dir, which must
// exist and be empty. src.MaxSize is for the archive and limits are for what
// is in it. The download fails if obj was replaced since it was found.
func readS3Files(ctx context.Context, c *s3.Client, src *config.S3Source, obj s3.Object, dir string, limits files.Limits) (*files.Set, error) {
	archive, unpacked := filepath.Join(dir, "archive"), filepath.Join(dir, "files")
	if err := os.Mkdir(unpacked, 0o700); err != nil {
		return nil, errors.New("cannot create a folder for the files backup")
	}
	if err := downloadArchive(ctx, c, src, obj, archive); err != nil {
		return nil, err
	}
	set, err := files.Read(ctx, archive, unpacked, limits)
	// The files are needed twice on this disk later, the archive never again.
	if rerr := os.Remove(archive); err == nil && rerr != nil {
		err = errors.New("cannot remove the downloaded files backup")
	}
	if err != nil {
		return nil, err
	}
	return set, nil
}

// downloadArchive downloads obj to the new file name.
func downloadArchive(ctx context.Context, c *s3.Client, src *config.S3Source, obj s3.Object, name string) error {
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- name is inside our own temp dir.
	if err != nil {
		return errors.New("cannot create a file for the files backup")
	}
	_, err = c.Download(ctx, src.Bucket, obj, out, int64(src.MaxSize))
	if cerr := out.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("cannot store the files backup: %w", cerr)
	}
	return err
}
