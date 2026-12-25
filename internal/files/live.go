package files

import (
	"errors"
	"os"
)

// CheckNotLive fails if name is a folder that a live app uses, holds one or
// is inside one. Reading it would prove that the app has its files, not that
// there is a backup of them.
//
// An archive in such a folder is fine: some apps write their backups there.
func CheckNotLive(name string, live []string) error {
	if fi, err := os.Stat(name); err != nil || !fi.IsDir() {
		return nil // Read says what is wrong.
	}
	for _, l := range live {
		if l == "" {
			return errors.New("cannot tell where the live app keeps its files")
		}
		if _, err := os.Stat(l); errors.Is(err, os.ErrNotExist) {
			continue
		}
		in, err := isInside(name, l)
		if err == nil && !in {
			in, err = isInside(l, name)
		}
		if err != nil {
			return errors.New("cannot tell whether the files backup is a folder that the live app uses")
		}
		if in {
			return errors.New("the files backup is a folder that the live app uses, not a backup of it")
		}
	}
	return nil
}
