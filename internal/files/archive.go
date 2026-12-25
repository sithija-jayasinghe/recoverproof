package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// readArchiveFile reads an archive on disk.
func (s *store) readArchiveFile(ctx context.Context, name string) error {
	f, err := os.Open(name) // #nosec G304 -- the path is from the user's own config.
	if err != nil {
		return fmt.Errorf("cannot be opened: %w", bare(err))
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot be read: %w", bare(err))
	}
	if before.Size() > s.limits.Bytes {
		return fmt.Errorf("is an archive of %d bytes, more than the limit of %d", before.Size(), s.limits.Bytes)
	}
	if err := s.readArchive(ctx, f, before.Size()); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx, io.NewSectionReader(f, 0, before.Size())}); err != nil {
		return fmt.Errorf("cannot be read: %w", bare(err))
	}
	s.sha256 = hex.EncodeToString(h.Sum(nil))
	after, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot be read: %w", bare(err))
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return errors.New("changed while it was read")
	}
	return nil
}

// readArchive finds out what kind of archive it is from its first bytes: a
// name can be wrong.
func (s *store) readArchive(ctx context.Context, f io.ReaderAt, size int64) error {
	head := make([]byte, 8)
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("cannot be read: %w", bare(err))
	}
	head = head[:n]
	all := &ctxReader{ctx, io.NewSectionReader(f, 0, size)}
	is := func(magic string) bool { return bytes.HasPrefix(head, []byte(magic)) }
	switch {
	case n == 0:
		return errors.New("is empty")
	case is("PK\x03\x04"), is("PK\x05\x06"):
		return s.readZip(ctx, f, size)
	case is("\x1f\x8b"):
		z, err := gzip.NewReader(all)
		if err != nil {
			return errDamaged(err)
		}
		return s.readTar(&ctxReader{ctx, z})
	case is("BZh") && bytes.HasSuffix(head, []byte("1AY&")), is("\xfd7zXZ\x00"), is("\x28\xb5\x2f\xfd"), is("7z\xbc\xaf\x27\x1c"):
		return errors.New("is compressed in a way that is not supported; use tar, tar.gz or zip")
	}
	return s.readTar(all)
}

func errDamaged(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("is cut off")
	}
	return fmt.Errorf("is damaged: %w", bare(err))
}

const (
	tarBlock = 512
	// maxPadding is far more than tar programs add after the end.
	maxPadding = 4 << 20
)

// countReader counts what was read.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (s *store) readTar(r io.Reader) error {
	in := &countReader{r: r}
	t := tar.NewReader(in)
	for {
		// What comes before the next entry: the rest of the current block.
		start := (in.n + tarBlock - 1) / tarBlock * tarBlock
		h, err := t.Next()
		if err == io.EOF {
			// An archive ends with an empty block. The tar package also
			// accepts one that just stops, but then files may be missing.
			if in.n < start+tarBlock {
				return errDamaged(io.EOF)
			}
			return checkPadding(in)
		}
		if err != nil {
			if s.entries == 0 && errors.Is(err, tar.ErrHeader) {
				return errors.New("is not a tar, tar.gz or zip archive")
			}
			return errDamaged(err)
		}
		if err := s.next(); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeGNUSparse:
			err = s.file(h.Name, h.Size, h.ModTime, t)
		case tar.TypeDir:
			err = s.folder(h.Name)
		case tar.TypeXGlobalHeader:
			// Notes about the archive, such as the commit it was made from.
		case tar.TypeLink:
			err = s.wrong("is a hard link")
		default:
			err = s.wrong("%s", kind(h.FileInfo().Mode()))
		}
		if err != nil {
			return err
		}
	}
}

// checkPadding reads to the end, where only zeros may be. Another archive
// there would be left out unnoticed, and gzip only compares its checksum at
// the end.
func checkPadding(r io.Reader) error {
	buf := make([]byte, 32<<10)
	for total := 0; ; {
		n, err := r.Read(buf)
		if len(bytes.Trim(buf[:n], "\x00")) > 0 {
			return errors.New("has more data after its end")
		}
		if total += n; total > maxPadding {
			return errors.New("has too much padding after its end")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errDamaged(err)
		}
	}
}

func (s *store) readZip(ctx context.Context, f io.ReaderAt, size int64) error {
	z, err := zip.NewReader(f, size)
	if err != nil {
		return fmt.Errorf("is a damaged or cut off zip archive: %w", bare(err))
	}
	for _, e := range z.File {
		if err := s.next(); err != nil {
			return err
		}
		if err := s.zipEntry(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) zipEntry(ctx context.Context, e *zip.File) error {
	const (
		encrypted = 0x1
		unix      = 3
		macOS     = 19
	)
	name := e.Name
	if e.NonUTF8 && !utf8.ValidString(name) {
		return s.wrong("has a name in an unknown character set")
	}
	// Some Windows programs write backslashes between folders. Elsewhere
	// they are part of a name.
	if system := e.CreatorVersion >> 8; system != unix && system != macOS {
		name = strings.ReplaceAll(name, `\`, "/")
	}
	mode := e.Mode()
	switch {
	case e.Flags&encrypted != 0:
		return s.wrong("is encrypted")
	case strings.HasSuffix(name, "/") || mode.IsDir():
		if e.UncompressedSize64 != 0 {
			return s.wrong("is a folder with data in it")
		}
		return s.folder(name)
	case !mode.IsRegular():
		return s.wrong("%s", kind(mode))
	case e.UncompressedSize64 > uint64(s.limits.Bytes): // #nosec G115 -- limits are positive.
		return fmt.Errorf("holds more than %d bytes", s.limits.Bytes)
	}
	r, err := e.Open()
	if err != nil {
		return s.wrong("cannot be read: %w", bare(err))
	}
	defer func() { _ = r.Close() }()
	return s.file(name, int64(e.UncompressedSize64), e.Modified, &ctxReader{ctx, r}) // #nosec G115 -- checked above.
}
