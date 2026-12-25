package appdrill

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
)

// Restored says what became of one files backup.
type Restored struct {
	Files int
	Bytes int64
	// OldDatabase counts copies of the app's database, and of the files
	// that SQLite keeps beside it, which were left out: the app gets the
	// database that the drill has checked.
	OldDatabase int
	// Hidden counts files that were left out because the app has another
	// mount in their place, where it would not see them.
	Hidden int
}

// databaseFiles are the endings of a database and what SQLite keeps beside it.
var databaseFiles = []string{"", "-wal", "-shm", "-journal"}

// item is a file on its way into the app.
type item struct {
	// name is where the loader has it.
	name    string
	from    string
	size    int64
	sha256  string
	modTime time.Time
}

// layout is everything that goes into the app's volumes.
type layout struct {
	folders map[string]bool
	items   []item
	taken   map[string]bool
}

func newLayout() *layout { return &layout{folders: map[string]bool{}, taken: map[string]bool{}} }

// folder adds a folder and the ones above it.
func (l *layout) folder(name string) {
	for ; name != "." && !l.folders[name]; name = path.Dir(name) {
		l.folders[name] = true
	}
}

func (l *layout) add(i item) error {
	if l.taken[i.name] {
		return errors.New("two restored files have the same place in the app")
	}
	l.taken[i.name] = true
	l.items = append(l.items, i)
	l.folder(path.Dir(i.name))
	return nil
}

// addSet adds a files backup under root, which is where the loader has the
// volume that r is on. database is the app's database in the loader. Two
// backups may share a folder of the app, but not a file.
func (l *layout) addSet(set *files.Set, r compose.Restore, root, database string) (Restored, error) {
	var out Restored
	top := path.Join(root, r.Path)
	l.folder(top)
	for _, name := range set.Folders {
		if !hidden(r, name) {
			l.folder(path.Join(top, name))
		}
	}
	for _, f := range set.Files {
		name := path.Join(top, f.Name)
		switch {
		case hidden(r, f.Name):
			out.Hidden++
			continue
		case oldDatabase(name, database):
			out.OldDatabase++
			continue
		}
		if err := l.add(item{name: name, from: f.Stored, size: f.Size, sha256: f.SHA256, modTime: f.ModTime}); err != nil {
			return out, err
		}
		out.Files++
		out.Bytes += f.Size
	}
	if out.Files == 0 {
		return out, errors.New("a files backup has nothing for the app but an old database or files it would not see")
	}
	return out, nil
}

// hidden reports whether another mount is where r would put a file.
func hidden(r compose.Restore, name string) bool {
	return slices.ContainsFunc(r.Hidden, func(h string) bool { return name == h || strings.HasPrefix(name, h+"/") })
}

func oldDatabase(name, database string) bool {
	return slices.ContainsFunc(databaseFiles, func(end string) bool { return name == database+end })
}

// Given is set without the files that the app does not get at r, so that
// nothing is said to be there that the app cannot see.
func Given(set *files.Set, app *compose.App, r compose.Restore) *files.Set {
	out := *set
	out.Files, out.Bytes = nil, 0
	for _, f := range set.Files {
		if hidden(r, f.Name) || r.Volume == app.DatabaseVolume && oldDatabase(path.Join(r.Path, f.Name), app.DatabasePath) {
			continue
		}
		out.Files = append(out.Files, f)
		out.Bytes += f.Size
	}
	return &out
}

// check fails if something is both a file and a folder.
func (l *layout) check() error {
	for _, i := range l.items {
		if l.folders[i.name] {
			return errors.New("a restored file is where the app has a folder")
		}
	}
	return nil
}

// CheckBackup fails if name, a files backup, is a folder that the live app or
// any other app of this engine uses.
func CheckBackup(name string, e *docker.Engine, app *compose.App) error {
	return files.CheckNotLive(name, append(slices.Clone(app.Live), e.DataDir))
}

// fillVolumes makes the app's volumes, and puts the database and the files
// from sets in them, one set for each of the app's Restores. It returns the
// volumes' full names.
//
// Everything in them is open to every user in the container. An app can run
// as any user, often one that is only known inside its image, and the
// volumes exist only in the drill.
func fillVolumes(ctx context.Context, p *docker.Project, app *compose.App, db Database, sets []*files.Set) (map[string]string, []Restored, error) {
	if len(sets) != len(app.Restores) {
		return nil, nil, fmt.Errorf("%d files backups for %d places in the app", len(sets), len(app.Restores))
	}
	// Where the loader has each volume.
	roots := map[string]string{app.DatabaseVolume: "volume"}
	names := []string{app.DatabaseVolume}
	add := func(volume string) {
		if roots[volume] == "" {
			roots[volume] = fmt.Sprintf("volume%d", len(names))
			names = append(names, volume)
		}
	}
	for _, v := range app.EmptyVolumes {
		add(v)
	}
	for _, r := range app.Restores {
		add(r.Volume)
	}

	l := newLayout()
	for _, name := range names {
		l.folder(roots[name])
	}
	size, err := os.Stat(db.Path)
	if err != nil {
		return nil, nil, errors.New("cannot read the restored database")
	}
	database := path.Join("volume", app.DatabasePath)
	if err := l.add(item{name: database, from: db.Path, size: size.Size(), sha256: db.SHA256}); err != nil {
		return nil, nil, err
	}
	var restored []Restored
	for i, r := range app.Restores {
		got, err := l.addSet(sets[i], r, roots[r.Volume], database)
		if err != nil {
			return nil, nil, err
		}
		restored = append(restored, got)
	}
	if err := l.check(); err != nil {
		return nil, nil, err
	}

	volumes := map[string]string{}
	var mounts []docker.Mount
	for _, name := range names {
		full, err := p.CreateVolume(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		volumes[name] = full
		mounts = append(mounts, docker.Mount{Volume: full, Target: "/" + roots[name]})
	}
	// Files get into a volume through a container. This one never runs, so
	// its image can be empty.
	image, err := p.ImportImage(ctx, "loader", emptyImage())
	if err != nil {
		return nil, nil, err
	}
	loader, err := p.Create(ctx, docker.Container{
		Name: "recoverproof-loader", Image: image, Command: []string{"/never-run"}, Mounts: mounts,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := l.copyInto(ctx, p, loader); err != nil {
		return nil, nil, err
	}
	return volumes, restored, nil
}

func emptyImage() io.Reader {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "volume/", Mode: 0o755})
	_ = w.Close()
	return &b
}

// copyInto streams everything into the loader's volumes.
func (l *layout) copyInto(ctx context.Context, p *docker.Project, loader string) error {
	r, w := io.Pipe()
	written := make(chan error, 1)
	go func() {
		err := l.write(w)
		_ = w.CloseWithError(err)
		written <- err
	}()
	err := p.CopyInto(ctx, loader, "/", r)
	_ = r.CloseWithError(errStopped)
	// What went wrong here says more than what docker made of it.
	if werr := <-written; werr != nil && !errors.Is(werr, errStopped) {
		return werr
	}
	switch {
	case err == nil || ctx.Err() != nil:
		return err
	case strings.Contains(err.Error(), "no space left"):
		return errors.New("cannot copy the restored data into the drill: no space left where Docker keeps its data")
	}
	// Docker's message can have the name of a file.
	return errors.New("cannot copy the restored data into the drill: docker did not take it")
}

var errStopped = errors.New("docker stopped reading")

// write makes an archive of the layout. It fails if a file is no longer what
// the drill has checked.
func (l *layout) write(out io.Writer) error {
	w := tar.NewWriter(out)
	// Every folder is named, starting with the ones the volumes are mounted
	// at. Docker would not change their mode if the archive were unpacked
	// right into them, and SQLite needs to add files next to its own.
	folders := make([]string, 0, len(l.folders))
	for name := range l.folders {
		folders = append(folders, name)
	}
	sort.Strings(folders)
	for _, name := range folders {
		if err := writeHeader(w, &tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o777}); err != nil {
			return err
		}
	}
	for _, i := range l.items {
		if err := i.write(w); err != nil {
			return err
		}
	}
	return w.Close()
}

var errChanged = errors.New("the restored data changed after it was checked")

func writeHeader(w *tar.Writer, h *tar.Header) error {
	err := w.WriteHeader(h)
	if err != nil && !errors.Is(err, errStopped) {
		// Without the reason, which has the name.
		return errors.New("cannot copy a restored file or folder into the drill")
	}
	return err
}

func (i item) write(w *tar.Writer) error {
	f, err := os.Open(i.from)
	if err != nil {
		return errors.New("cannot read the restored data")
	}
	defer func() { _ = f.Close() }()
	if err := writeHeader(w, &tar.Header{Typeflag: tar.TypeReg, Name: i.name, Mode: 0o666, Size: i.size, ModTime: i.modTime}); err != nil {
		return err
	}
	hash := sha256.New()
	switch _, err := io.Copy(w, io.TeeReader(f, hash)); {
	case errors.Is(err, tar.ErrWriteTooLong):
		return errChanged
	case err != nil:
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != i.sha256 {
		return errChanged
	}
	return nil
}
