package drill

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sithija-jayasinghe/recoverproof/internal/appdrill"
	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
	"github.com/sithija-jayasinghe/recoverproof/internal/s3"
)

// filesRun is the part of a drill that restores and checks files backups.
type filesRun struct {
	d       *run
	backups []*filesBackup
}

type filesBackup struct {
	cfg *config.Files
	r   *report.Files
	// client and obj are set for an archive in S3.
	client *s3.Client
	obj    s3.Object
	set    *files.Set
}

// filesSteps names the checks of one files backup, in order.
func filesSteps(f *config.Files) []string {
	var steps []string
	if f.MinFiles > 0 {
		steps = append(steps, "files."+f.Name+".min_files")
	}
	if f.ListedBy != "" {
		steps = append(steps, "files."+f.Name+".listed")
	}
	return steps
}

// prepareFiles prechecks every files backup, and reports whether all can be
// restored. app is nil in a drill without one.
func (d *run) prepareFiles(ctx context.Context, app *appRun) (*filesRun, bool) {
	fr, ok := &filesRun{d: d}, true
	for i := range d.cfg.Files {
		f := &d.cfg.Files[i]
		b := &filesBackup{cfg: f, r: &d.r.Files[i]}
		fr.backups = append(fr.backups, b)
		if !d.stepNote("precheck.files."+f.Name, "precheck", func() (string, error) { return b.precheck(ctx, d, app) }) {
			ok = false
		}
	}
	return fr, ok
}

func (b *filesBackup) precheck(ctx context.Context, d *run, app *appRun) (note string, err error) {
	if src := b.cfg.S3; src != nil {
		if b.client, err = newS3Client(src, d.opt.Getenv); err != nil {
			return "", err
		}
		if b.obj, note, err = findObject(ctx, b.client, src); err != nil {
			return "", err
		}
		b.r.Path, b.r.SizeBytes, b.r.ETag = "s3://"+src.Bucket+"/"+b.obj.Key, &b.obj.Size, b.obj.ETag
		if !b.obj.LastModified.IsZero() {
			b.r.ModifiedAt = b.obj.LastModified.UTC().Format(report.TimeFormat)
		}
		if b.obj.Size > int64(src.MaxSize) {
			return "", fmt.Errorf("the files backup is %d bytes, more than max_size (%d)", b.obj.Size, int64(src.MaxSize))
		}
		return note, nil
	}
	fi, err := os.Stat(b.cfg.Path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", errors.New("the files backup was not found")
	case err != nil:
		return "", errors.New("the files backup cannot be read")
	case !fi.IsDir():
		size := fi.Size()
		b.r.SizeBytes, b.r.ModifiedAt = &size, fi.ModTime().UTC().Format(report.TimeFormat)
	case app != nil && app.usable:
		return "", appdrill.CheckBackup(b.cfg.Path, app.engine, app.app)
	}
	return "", nil
}

// restore reads every files backup into dir, and reports whether all were
// read completely.
func (fr *filesRun) restore(ctx context.Context, dir string) bool {
	ok := true
	for i, b := range fr.backups {
		if !fr.d.stepNote("restore.files."+b.cfg.Name, "restore", func() (string, error) {
			return b.restore(ctx, filepath.Join(dir, fmt.Sprintf("files%d", i)))
		}) {
			ok = false
		}
	}
	return ok
}

func (b *filesBackup) restore(ctx context.Context, dir string) (string, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", errors.New("cannot create a folder for the files backup")
	}
	limits := files.Limits{Bytes: int64(b.cfg.MaxSize), Entries: int(b.cfg.MaxFiles)}
	var set *files.Set
	var err error
	if b.client != nil {
		set, err = readS3Files(ctx, b.client, b.cfg.S3, b.obj, dir, limits)
	} else {
		set, err = files.Read(ctx, b.cfg.Path, dir, limits)
	}
	if err != nil {
		return "", err
	}
	b.set = set
	count := len(set.Files)
	b.r.FileCount, b.r.FileBytes, b.r.SHA256 = &count, &set.Bytes, set.SHA256
	return fmt.Sprintf("%d file(s), %d bytes", count, set.Bytes), nil
}

// check runs the checks on what was restored. With an app, only the files
// that it gets count.
func (fr *filesRun) check(ctx context.Context, db *sql.DB, app *appRun) {
	for i, b := range fr.backups {
		if b.set == nil {
			fr.d.filesNotRun(b.cfg, "the files backup could not be restored")
			continue
		}
		set := b.set
		if app != nil {
			set = appdrill.Given(set, app.app, app.app.Restores[i])
		}
		if want := int64(b.cfg.MinFiles); want > 0 {
			fr.d.stepNote("files."+b.cfg.Name+".min_files", "files", func() (string, error) {
				n, extras := countFiles(set)
				note := fmt.Sprintf("%d file(s)", n)
				if extras > 0 {
					note += fmt.Sprintf(", not counting %d that a Mac added", extras)
				}
				if n < want {
					return "", fmt.Errorf("%s, want at least %d", note, want)
				}
				return note, nil
			})
		}
		if b.cfg.ListedBy != "" {
			fr.d.stepNote("files."+b.cfg.Name+".listed", "files", func() (string, error) {
				return checkListed(ctx, db, b.cfg.ListedBy, set)
			})
		}
	}
}

// countFiles counts the files of a backup, apart from those that a Mac added
// to the archive: they would make up for files that are lost.
func countFiles(set *files.Set) (n, extras int64) {
	for _, f := range set.Files {
		if f.MacExtra {
			extras++
		} else {
			n++
		}
	}
	return n, extras
}

// sets are the files for each of app.Restores.
func (fr *filesRun) sets() []*files.Set {
	var out []*files.Set
	for _, b := range fr.backups {
		out = append(out, b.set)
	}
	return out
}

// given records what the app got.
func (fr *filesRun) given(got []appdrill.Restored) {
	for i, b := range fr.backups {
		b.r.RestoredTo = b.cfg.RestoreTo
		b.r.LeftOutDatabase, b.r.LeftOutHidden = &got[i].OldDatabase, &got[i].Hidden
	}
}

func (d *run) filesNotRun(f *config.Files, why string) {
	for _, name := range filesSteps(f) {
		d.fail(name, "files", "not run: "+why)
	}
}

// restorePlaces lists where the app gets each files backup.
func restorePlaces(cfg *config.Config) []string {
	var out []string
	for _, f := range cfg.Files {
		out = append(out, f.RestoreTo)
	}
	return out
}
