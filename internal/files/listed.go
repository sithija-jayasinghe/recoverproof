package files

import (
	"errors"
	"fmt"
	"strings"
)

// ListCheck compares a backup with the files that the app's database lists.
// Listed names come from a backup too, so they are only looked up in the Set
// and never opened.
type ListCheck struct {
	files map[string]File
	rows  int64
	// bySize and bySum count the files that a size or checksum proved right.
	bySize, bySum int64

	noName, badName, missing, otherSize, changed, noProof, badProof int64
}

// NewListCheck starts a check of the files in s.
func (s *Set) NewListCheck() *ListCheck {
	c := &ListCheck{files: make(map[string]File, len(s.Files))}
	for _, f := range s.Files {
		c.files[f.Name] = f
	}
	return c
}

// Row checks one listed file, given its name as the database returned it.
func (c *ListCheck) Row(name any) { c.find(name) }

// RowWithProof is Row for a list that also has each file's size in bytes, as
// a whole number, or its SHA-256, as text.
func (c *ListCheck) RowWithProof(name, proof any) {
	f, ok := c.find(name)
	if !ok {
		return
	}
	switch p := proof.(type) {
	case nil:
		c.noProof++
	case int64:
		if p != f.Size {
			c.otherSize++
			return
		}
		c.bySize++
	case string:
		switch {
		case !isSHA256(p):
			c.badProof++
		case !strings.EqualFold(p, f.SHA256):
			c.changed++
		default:
			c.bySum++
		}
	default:
		c.badProof++
	}
}

func (c *ListCheck) find(name any) (File, bool) {
	c.rows++
	var text string
	switch n := name.(type) {
	case string:
		text = n
	case []byte:
		text = string(n)
	}
	if text == "" {
		c.noName++
		return File{}, false
	}
	clean, err := cleanName(text)
	if err != nil {
		c.badName++
		return File{}, false
	}
	f, ok := c.files[clean]
	if !ok {
		c.missing++
	}
	return f, ok
}

// Result fails unless every listed file is in the backup and as listed. The
// note says what was compared. Neither has a file's name.
func (c *ListCheck) Result() (note string, err error) {
	if c.rows == 0 {
		return "", errors.New("the database lists no files")
	}
	var wrong []string
	for _, w := range []struct {
		n    int64
		what string
	}{
		{c.missing, "missing from the backup"},
		{c.otherSize, "of another size"},
		{c.changed, "with another checksum"},
		{c.noName, "listed without a path"},
		{c.badName, "listed with a path that cannot be in a backup"},
		{c.noProof, "listed without a size or checksum"},
		{c.badProof, "listed with something that is not a size or a SHA-256"},
	} {
		if w.n > 0 {
			wrong = append(wrong, fmt.Sprintf("%d %s", w.n, w.what))
		}
	}
	if len(wrong) > 0 {
		return "", fmt.Errorf("of %d listed file(s): %s", c.rows, strings.Join(wrong, ", "))
	}
	switch proved := c.bySize + c.bySum; {
	case proved == 0:
		return fmt.Sprintf("%d listed file(s) found, by name only", c.rows), nil
	case c.bySize == 0:
		return fmt.Sprintf("%d listed file(s) found, with the right SHA-256", c.rows), nil
	case c.bySum == 0:
		return fmt.Sprintf("%d listed file(s) found, with the right size", c.rows), nil
	}
	return fmt.Sprintf("%d listed file(s) found, %d with the right SHA-256 and %d with the right size", c.rows, c.bySum, c.bySize), nil
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
