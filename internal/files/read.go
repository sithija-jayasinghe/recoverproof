package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Read copies the backup at name into dir, which must exist and be empty.
// The backup is a folder or an archive, and is only ever opened for reading.
func Read(ctx context.Context, name, dir string, limits Limits) (*Set, error) {
	s, err := newStore(dir, limits)
	if err != nil {
		return nil, err
	}
	// The name is the user's own, so it may be a link, such as "latest".
	before, err := os.Stat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("the files backup was not found")
		}
		return nil, fmt.Errorf("cannot read the files backup: %w", bare(err))
	}
	switch {
	case before.IsDir():
		err = s.readFolder(ctx, name)
	case before.Mode().IsRegular():
		err = s.readArchiveFile(ctx, name)
	default:
		return nil, errors.New("the files backup is not a folder or a file")
	}
	var set *Set
	if err == nil {
		set, err = s.finish()
	}
	if err != nil {
		return nil, fmt.Errorf("the files backup %w", err)
	}
	return set, nil
}

// readFolder reads every file under name.
func (s *store) readFolder(ctx context.Context, name string) error {
	if inside, err := isInside(s.dir, name); err != nil || inside {
		return errors.New("holds the drill's own directory")
	}
	// A Root cannot be left through a link that appears while it is read.
	root, err := os.OpenRoot(name)
	if err != nil {
		return fmt.Errorf("cannot be opened: %w", bare(err))
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("has a folder that cannot be read: %w", bare(err))
		}
		if p == "." {
			return nil
		}
		if err := s.next(); err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return s.folder(p)
		case !d.Type().IsRegular():
			return s.wrong("%s", kind(d.Type()))
		}
		return s.copyFrom(ctx, root, p, d)
	})
}

// copyFrom stores one file of a folder, and fails if it changes meanwhile.
func (s *store) copyFrom(ctx context.Context, root *os.Root, name string, d fs.DirEntry) error {
	listed, err := d.Info()
	if err != nil {
		return s.wrong("cannot be read: %w", bare(err))
	}
	f, err := root.Open(name)
	if err != nil {
		return s.wrong("cannot be read: %w", bare(err))
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return s.wrong("cannot be read: %w", bare(err))
	}
	if !os.SameFile(listed, opened) {
		return s.wrong("changed while it was read")
	}
	if err := s.file(filepath.ToSlash(name), opened.Size(), opened.ModTime(), &ctxReader{ctx, f}); err != nil {
		return err
	}
	return s.unchanged(f, opened)
}

// unchanged fails if an open file is not as it was before it was read.
func (s *store) unchanged(f *os.File, before fs.FileInfo) error {
	after, err := f.Stat()
	if err != nil {
		return s.wrong("cannot be read: %w", bare(err))
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return s.wrong("changed while it was read")
	}
	return nil
}

// isInside reports whether dir is folder or somewhere in it.
func isInside(dir, folder string) (bool, error) {
	want, err := os.Stat(folder)
	if err != nil {
		return false, err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return false, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return false, err
	}
	for {
		fi, err := os.Stat(dir)
		if err != nil {
			return false, err
		}
		if os.SameFile(fi, want) {
			return true, nil
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false, nil
		}
		dir = up
	}
}
