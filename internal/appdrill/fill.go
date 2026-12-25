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
	"strings"

	"github.com/sithija-jayasinghe/recoverproof/internal/compose"
	"github.com/sithija-jayasinghe/recoverproof/internal/docker"
)

// fillVolumes makes the app's volumes and puts the database in its own. It
// returns the volumes' full names.
//
// The database, its folder and the empty volumes are open to every user in
// the container. An app can run as any user, often one that is only known
// inside its image, and the volumes exist only in the drill.
func fillVolumes(ctx context.Context, p *docker.Project, app *compose.App, db Database) (map[string]string, error) {
	volumes := map[string]string{}
	for _, name := range append([]string{app.DatabaseVolume}, app.EmptyVolumes...) {
		full, err := p.CreateVolume(ctx, name)
		if err != nil {
			return nil, err
		}
		volumes[name] = full
	}
	// Files get into a volume through a container. This one never runs, so
	// its image can be empty.
	image, err := p.ImportImage(ctx, "loader", emptyImage())
	if err != nil {
		return nil, err
	}
	mounts := []docker.Mount{{Volume: volumes[app.DatabaseVolume], Target: "/volume"}}
	var empty []string
	for i, name := range app.EmptyVolumes {
		empty = append(empty, fmt.Sprintf("empty%d", i))
		mounts = append(mounts, docker.Mount{Volume: volumes[name], Target: "/" + empty[i]})
	}
	loader, err := p.Create(ctx, docker.Container{
		Name: "recoverproof-loader", Image: image, Command: []string{"/never-run"}, Mounts: mounts,
	})
	if err != nil {
		return nil, err
	}
	if err := copyDatabase(ctx, p, loader, empty, app.DatabasePath, db); err != nil {
		return nil, err
	}
	return volumes, nil
}

func emptyImage() io.Reader {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "volume/", Mode: 0o755})
	_ = w.Close()
	return &b
}

// copyDatabase streams the database into the loader's volume, and fails if
// it is no longer the file that the drill checked. empty are the folders
// where the loader has the volumes that stay empty.
func copyDatabase(ctx context.Context, p *docker.Project, loader string, empty []string, target string, db Database) error {
	f, err := os.Open(db.Path)
	if err != nil {
		return fmt.Errorf("cannot read the restored database: %w", err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot read the restored database: %w", err)
	}
	r, w := io.Pipe()
	hash := sha256.New()
	written := make(chan error, 1)
	go func() {
		err := writeArchive(w, empty, target, fi.Size(), io.TeeReader(f, hash))
		_ = w.CloseWithError(err)
		written <- err
	}()
	err = p.CopyInto(ctx, loader, "/", r)
	_ = r.CloseWithError(errors.New("docker stopped reading"))
	if werr := <-written; err == nil && werr != nil {
		err = werr
	}
	if err != nil {
		return fmt.Errorf("cannot copy the database into the drill: %w", err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != db.SHA256 {
		return errors.New("the restored database changed after it was checked")
	}
	return nil
}

func writeArchive(out io.Writer, empty []string, target string, size int64, data io.Reader) error {
	w := tar.NewWriter(out)
	for _, d := range empty {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o777}); err != nil {
			return err
		}
	}
	// Each folder down to the file, starting with the one the volume is
	// mounted at. Docker would not change that one's mode if the archive were
	// unpacked right into it, and SQLite needs to add files next to its own.
	target = path.Join("volume", target)
	parts := strings.Split(path.Dir(target), "/")
	for i := range parts {
		d := strings.Join(parts[:i+1], "/")
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o777}); err != nil {
			return err
		}
	}
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: target, Mode: 0o666, Size: size}); err != nil {
		return err
	}
	if _, err := io.Copy(w, data); err != nil {
		return err
	}
	return w.Close()
}
