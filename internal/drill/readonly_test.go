package drill

import (
	"context"
	"path/filepath"
	"testing"
)

// Custom SQL must not be able to change the restored copy, or switch off
// what stops it: a later check would then test something else than the
// backup.
func TestCustomSQLIsReadOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	other := filepath.Join(dir, "other.db")
	makeDB(t, other, "CREATE TABLE users (id)", "INSERT INTO users VALUES (1)")
	db, err := openSandbox(ctx, appDB(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for _, q := range []string{
		"PRAGMA query_only=0",
		"PRAGMA query_only(0)",
		"PRAGMA Query_Only = off",
		"PRAGMA writable_schema=1",
		"PRAGMA trusted_schema=1",
		"PRAGMA user_version=7",
		"PRAGMA journal_mode=DELETE",
		"DELETE FROM leads WHERE id = 1 RETURNING 1",
		"INSERT INTO leads (email) VALUES ('x') RETURNING 1",
		"UPDATE leads SET email = 'x' RETURNING 1",
		"CREATE TEMP TABLE t AS SELECT 1",
		"DROP TABLE clicks",
		"ATTACH DATABASE '" + other + "' AS other",
		"VACUUM INTO '" + filepath.Join(dir, "copy.db") + "'",
		"SELECT 1; PRAGMA query_only=0",
	} {
		if _, err := singleValue(ctx, db, q); err == nil {
			t.Errorf("%s: want an error", q)
		}
		// The attempt must leave the guard on and the data alone.
		if v, err := singleValue(ctx, db, "PRAGMA query_only"); err != nil || v != int64(1) {
			t.Fatalf("after %q: query_only = %v, %v; want 1", q, v, err)
		}
		if v, err := singleValue(ctx, db, "SELECT count(*) FROM leads"); err != nil || v != int64(3) {
			t.Fatalf("after %q: %v leads, %v; want 3", q, v, err)
		}
	}
}

// Everything a check may reasonably read keeps working.
func TestCustomSQLCanRead(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "app.db")
	makeSearchDB(t, p,
		"CREATE TABLE leads (id INTEGER PRIMARY KEY, email TEXT)",
		"CREATE INDEX leads_email ON leads (email)",
		"INSERT INTO leads (email) VALUES ('a'), ('b')",
		"CREATE VIEW recent AS SELECT * FROM leads WHERE id > 1",
		"CREATE VIRTUAL TABLE docs USING fts5(body)",
		"INSERT INTO docs VALUES ('hello world')",
		"CREATE VIRTUAL TABLE boxes USING rtree(id, x0, x1)",
		"INSERT INTO boxes VALUES (1, 0, 5)",
		"PRAGMA user_version = 12",
	)
	db, err := openSandbox(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	for q, want := range map[string]int64{
		"SELECT count(*) FROM recent":                        1,
		"SELECT count(*) FROM docs WHERE docs MATCH 'hello'": 1,
		"SELECT count(*) FROM boxes WHERE x0 >= 0":           1,
		"PRAGMA user_version":                                12,
		"SELECT count(*) FROM pragma_table_info('leads')":    2,
		"SELECT count(*) FROM pragma_index_list('leads')":    1,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 5) SELECT max(i) FROM n": 5,
	} {
		if v, err := singleValue(ctx, db, q); err != nil || v != want {
			t.Errorf("%s = %v, %v; want %d", q, v, err, want)
		}
	}
	if err := checkIntegrity(ctx, db); err != nil {
		t.Errorf("integrity: %v", err)
	}
	if err := checkForeignKeys(ctx, db); err != nil {
		t.Errorf("foreign keys: %v", err)
	}
}
