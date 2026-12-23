package drill

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
	"github.com/ncruces/go-sqlite3/ext/rtree"
)

// makeSearchDB is makeDB with the full-text and R-Tree modules loaded.
func makeSearchDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path}
	db, err := driver.Open(u.String(), func(c *sqlite3.Conn) error {
		return errors.Join(fts5.Register(c), rtree.Register(c))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// A damaged full-text index leaves the main table intact, so only a real
// check of the index finds it.
func TestIntegrityChecksFullTextIndex(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "app.db")
	makeSearchDB(t, p,
		"CREATE VIRTUAL TABLE docs USING fts5(body)",
		"INSERT INTO docs VALUES ('hello world'), ('goodbye')",
		"UPDATE docs_content SET c0 = 'something else' WHERE id = 1",
	)
	db, err := openSandbox(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := checkIntegrity(ctx, db); err == nil {
		t.Error("a full-text index that no longer matches its table must fail")
	}
}
