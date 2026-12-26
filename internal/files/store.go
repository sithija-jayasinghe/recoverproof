// Package files reads a backup of an app's files, from a folder or an
// archive, into a private directory.
//
// A backup is not trusted. Names from it are only kept in memory: on disk,
// the files have numbers, so no name can point outside the directory, hide
// another file or be too long for the machine. Anything that cannot be
// restored as it is fails the whole read, and nothing is skipped. Names can be
// personal data, so errors say which entry is wrong but never its name.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Limits keep a backup from filling the disk. They are counted while
// reading, because an archive can lie about its size.
type Limits struct {
	// Bytes is how much all files may hold together, unpacked, and how
	// large an archive may be: a zip's list of files is read all at once.
	Bytes int64
	// Entries is how many files and folders there may be.
	Entries int
}

// File is one file of the backup.
type File struct {
	// Name is the path in the backup, with forward slashes and without a
	// leading "./". Never use it as a path on this machine.
	Name    string
	Size    int64
	SHA256  string
	ModTime time.Time
	// Stored is where the copy is.
	Stored string
	// MacExtra is set for a file that a Mac added to an archive beside a real
	// one, with its settings. It is restored like any other.
	MacExtra bool
}

// Set is a backup that was read completely.
type Set struct {
	// Files and Folders are sorted by name. Folders has the ones that the
	// backup names, which are not always all of them.
	Files   []File
	Folders []string
	Bytes   int64
	// SHA256 is of the archive itself, and empty for a folder.
	SHA256 string
}

// store collects what a backup holds.
type store struct {
	dir     string
	limits  Limits
	entries int
	bytes   int64
	sha256  string
	files   map[string]File
	folders map[string]bool
}

func newStore(dir string, limits Limits) (*store, error) {
	if limits.Bytes <= 0 || limits.Entries <= 0 {
		return nil, errors.New("reading files needs limits")
	}
	return &store{dir: dir, limits: limits, files: map[string]File{}, folders: map[string]bool{}}, nil
}

// next counts an entry. It comes before anything else is done with it.
func (s *store) next() error {
	if s.entries >= s.limits.Entries {
		return fmt.Errorf("holds more than %d files and folders", s.limits.Entries)
	}
	s.entries++
	return nil
}

// wrong is an error about the current entry.
func (s *store) wrong(format string, args ...any) error {
	return fmt.Errorf("entry %d %w", s.entries, fmt.Errorf(format, args...))
}

func (s *store) folder(name string) error {
	clean, err := cleanName(name)
	if err != nil {
		return s.wrong("%w", err)
	}
	if clean != "" {
		s.folders[clean] = true
	}
	return nil
}

// file stores the current entry. size is what the backup says it holds.
func (s *store) file(name string, size int64, modTime time.Time, r io.Reader) error {
	clean, err := cleanName(name)
	if err == nil && clean == "" {
		err = errNoName
	}
	if err != nil {
		return s.wrong("%w", err)
	}
	if _, twice := s.files[clean]; twice {
		return s.wrong("has the same name as an earlier file")
	}

	// Not too many files in one directory.
	n := len(s.files)
	dir := filepath.Join(s.dir, fmt.Sprintf("%06d", n/1000))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot store a file: %w", bare(err))
	}
	f := File{Name: clean, ModTime: modTime, Stored: filepath.Join(dir, fmt.Sprintf("%09d", n))}
	out, err := os.OpenFile(f.Stored, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("cannot store a file: %w", bare(err))
	}
	left := s.limits.Bytes - s.bytes
	hash := sha256.New()
	var start head
	f.Size, err = io.Copy(io.MultiWriter(out, hash, &start), io.LimitReader(r, left+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return s.wrong("is cut off")
	case err != nil:
		return s.wrong("cannot be copied: %w", bare(err))
	case f.Size > left:
		return fmt.Errorf("holds more than %d bytes", s.limits.Bytes)
	case f.Size != size:
		return s.wrong("has %d bytes, but should have %d", f.Size, size)
	}
	f.SHA256 = hex.EncodeToString(hash.Sum(nil))
	f.MacExtra = isMacExtra(clean, start)
	s.bytes += f.Size
	s.files[clean] = f
	return nil
}

// head keeps the first bytes that are written to it.
type head []byte

func (h *head) Write(p []byte) (int, error) {
	if n := len(macExtraStart) - len(*h); n > 0 {
		*h = append(*h, p[:min(n, len(p))]...)
	}
	return len(p), nil
}

// macExtraStart is how every AppleDouble file starts.
const macExtraStart = "\x00\x05\x16\x07"

// isMacExtra reports whether a file is an AppleDouble file, "._name", which
// a Mac's tar and Finder add for "name". The name alone is not enough: a user
// can upload a file that is called that.
func isMacExtra(name string, start head) bool {
	return strings.HasPrefix(path.Base(name), "._") && string(start) == macExtraStart
}

// finish checks the backup as a whole.
func (s *store) finish() (*Set, error) {
	if len(s.files) == 0 {
		return nil, errors.New("holds no files")
	}
	set := &Set{Bytes: s.bytes, SHA256: s.sha256}
	for name, f := range s.files {
		if s.folders[name] || s.insideFile(name) {
			return nil, errBoth
		}
		set.Files = append(set.Files, f)
	}
	for name := range s.folders {
		if s.insideFile(name) {
			return nil, errBoth
		}
		set.Folders = append(set.Folders, name)
	}
	sort.Slice(set.Files, func(i, j int) bool { return set.Files[i].Name < set.Files[j].Name })
	sort.Strings(set.Folders)
	return set, nil
}

// insideFile reports whether one of the folders in name is a file.
func (s *store) insideFile(name string) bool {
	for i := range len(name) {
		if name[i] == '/' {
			if _, ok := s.files[name[:i]]; ok {
				return true
			}
		}
	}
	return false
}

var (
	errNoName = errors.New("has no name")
	errBoth   = errors.New("has a file and a folder with the same name")
)

// What Linux allows, where the app will run.
const (
	maxName = 4095
	maxPart = 255
)

// cleanName gives a name its only form, so that names can be compared. The
// top folder itself is "".
func cleanName(name string) (string, error) {
	switch {
	case name == "":
		return "", errNoName
	case len(name) > maxName:
		return "", errors.New("has a name that is too long")
	case strings.Contains(name, "\x00"):
		return "", errors.New("has a name with a zero byte")
	case name[0] == '/':
		return "", errors.New("has an absolute path")
	}
	var parts []string
	for _, p := range strings.Split(name, "/") {
		switch {
		case p == "" || p == ".":
			continue
		case p == "..":
			return "", errors.New(`has ".." in its path`)
		case len(p) > maxPart:
			return "", errors.New("has a name that is too long")
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "/"), nil
}

// kind says what an entry is that cannot be restored.
func kind(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "is a symbolic link"
	case m&(fs.ModeDevice|fs.ModeCharDevice) != 0:
		return "is a device"
	case m&fs.ModeNamedPipe != 0:
		return "is a pipe"
	case m&fs.ModeSocket != 0:
		return "is a socket"
	}
	return "is not an ordinary file"
}

// bare removes the path that errors from the system carry.
func bare(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}

// ctxReader stops a long read when the drill runs out of time.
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
