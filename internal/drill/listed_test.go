package drill

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/files"
)

// openDB makes a database and opens it the way a drill does.
func openDB(t *testing.T, stmts ...string) *sql.DB {
	t.Helper()
	name := filepath.Join(t.TempDir(), "app.db")
	makeDB(t, name, stmts...)
	db, err := openSandbox(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func readFiles(t *testing.T, content map[string]string) *files.Set {
	t.Helper()
	dir := t.TempDir()
	for name, data := range content {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set, err := files.Read(context.Background(), dir, t.TempDir(), files.Limits{Bytes: 1 << 20, Entries: 100})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// The tables of two real apps, as far as their files go.
func TestCheckListedLikeRealApps(t *testing.T) {
	paperless := openDB(t,
		`CREATE TABLE documents_document (id integer PRIMARY KEY, filename varchar(1024) UNIQUE, checksum varchar(64) NOT NULL, deleted_at datetime)`,
		fmt.Sprintf(`INSERT INTO documents_document VALUES (1, '2026/secret bill.pdf', '%s', NULL), (2, '0000002.txt', '%s', '2026-12-25 04:48:13')`, sum("bill"), sum("note")))
	linkding := openDB(t,
		`CREATE TABLE bookmarks_bookmarkasset (id integer PRIMARY KEY, file varchar(2048) NOT NULL, file_size integer, status varchar(64) NOT NULL)`,
		`INSERT INTO bookmarks_bookmarkasset VALUES (1, 'secret.gz', 4, 'complete'), (2, 'b.gz', 5, 'complete'), (3, '', NULL, 'pending')`)
	const (
		documents = `SELECT 'documents/originals/' || filename, checksum FROM documents_document`
		assets    = `SELECT 'assets/' || file, file_size FROM bookmarks_bookmarkasset WHERE status = 'complete'`
	)
	for _, tt := range []struct {
		name       string
		db         *sql.DB
		query      string
		files      map[string]string
		note, fail string
	}{
		{"documents", paperless, documents, map[string]string{"documents/originals/2026/secret bill.pdf": "bill", "documents/originals/0000002.txt": "note", "media.lock": ""}, "2 listed file(s) found, with the right SHA-256", ""},
		{"document lost", paperless, documents, map[string]string{"documents/originals/0000002.txt": "note"}, "", "of 2 listed file(s): 1 missing"},
		{"document cut off", paperless, documents, map[string]string{"documents/originals/2026/secret bill.pdf": "bil", "documents/originals/0000002.txt": "note"}, "", "1 with another checksum"},
		{"document changed, same size", paperless, documents, map[string]string{"documents/originals/2026/secret bill.pdf": "bull", "documents/originals/0000002.txt": "note"}, "", "1 with another checksum"},
		{"assets", linkding, assets, map[string]string{"assets/secret.gz": "1234", "assets/b.gz": "12345"}, "2 listed file(s) found, with the right size", ""},
		{"paths only", linkding, `SELECT 'assets/' || file FROM bookmarks_bookmarkasset WHERE status = 'complete'`, map[string]string{"assets/secret.gz": "changed", "assets/b.gz": ""}, "2 listed file(s) found, by name only", ""},
		{"asset lost", linkding, assets, map[string]string{"assets/b.gz": "12345"}, "", "1 missing"},
		{"asset cut off", linkding, assets, map[string]string{"assets/secret.gz": "12", "assets/b.gz": "12345"}, "", "1 of another size"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			note, err := checkListed(context.Background(), tt.db, tt.query, readFiles(t, tt.files))
			if tt.fail == "" {
				if err != nil || note != tt.note {
					t.Errorf("got %q, %v; want %q", note, err, tt.note)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.fail) || strings.Contains(err.Error(), "secret") {
				t.Errorf("got %v, want an error with %q and no names", err, tt.fail)
			}
		})
	}
}

func TestCheckListedFailsClosed(t *testing.T) {
	db := openDB(t, `CREATE TABLE f (path TEXT, size INTEGER)`, `INSERT INTO f VALUES ('a', 1), ('b', NULL), (NULL, 1)`)
	set := readFiles(t, map[string]string{"a": "x", "b": "y"})
	for query, want := range map[string]string{
		`SELECT path FROM f WHERE 0`:                 "lists no files",
		`SELECT path, size FROM f`:                   "1 listed without a path, 1 listed without a size",
		`SELECT path, size, 1 FROM f`:                "3 columns",
		`SELECT other FROM f`:                        "no such column",
		`SELECT path FROM missing`:                   "no such table",
		`DELETE FROM f RETURNING path`:               "not authorized",
		`UPDATE f SET size = 1 RETURNING path, size`: "not authorized",
		`ATTACH 'other.db' AS other`:                 "not authorized",
		// Fails after a good row: what was seen until then must not count.
		`SELECT path, abs(CASE path WHEN 'a' THEN 1 ELSE -9223372036854775807 - 1 END) FROM f`: "integer overflow",
	} {
		if note, err := checkListed(context.Background(), db, query, set); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %q, %v; want an error with %q", query, note, err, want)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM f WHERE path IS NOT NULL AND size IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the data changed: %d, %v", n, err)
	}

	// A list without an end, which a hostile view could be.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := checkListed(ctx, db, `WITH RECURSIVE r(p) AS (SELECT 'a' UNION ALL SELECT p FROM r) SELECT p FROM r`, set); err == nil {
		t.Error("want it to stop when the time is up")
	}
}
