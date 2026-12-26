package drill

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/files"

	// Pure-Go SQLite driver. Only this file knows which driver is used.
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
	"github.com/ncruces/go-sqlite3/ext/rtree"
)

// openSandbox opens the sandbox copy of the database.
//
// The copy is opened read-write so SQLite can create its own temporary files
// for WAL-mode databases, but checks and custom SQL cannot change data: every
// statement is vetted by readOnly, and the connection is query_only as well.
// The schema is not trusted (a backup may be hostile) and memory-mapped I/O
// is off.
func openSandbox(ctx context.Context, path string) (*sql.DB, error) {
	q := url.Values{}
	q.Set("mode", "rw")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "trusted_schema(0)")
	q.Add("_pragma", "cell_size_check(1)")
	q.Add("_pragma", "mmap_size(0)")
	u := fileURI(filepath.ToSlash(path))
	u.RawQuery = q.Encode()

	// setUpSandbox runs after the pragmas above, on every new connection.
	db, err := driver.Open(u.String(), setUpSandbox)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Reading the schema proves the file opens as a database.
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cannot open as a SQLite database: %w", err)
	}
	return db, nil
}

// fileURI turns an absolute path with forward slashes into a file: URI. A
// Windows path such as C:/dir/x.db becomes file:C:/dir/x.db: with file:// the
// drive is read as a host name, and with file:/// the driver looks for a
// directory called /C:.
func fileURI(path string) *url.URL {
	if strings.HasPrefix(path, "/") {
		return &url.URL{Scheme: "file", Path: path}
	}
	escaped := (&url.URL{Path: "/" + path}).EscapedPath()
	return &url.URL{Scheme: "file", Opaque: strings.TrimPrefix(escaped, "/")}
}

// setUpSandbox prepares a new connection to the restored copy.
func setUpSandbox(c *sqlite3.Conn) error {
	// Without these modules, SQLite cannot read full-text and R-Tree tables,
	// and integrity_check passes over their indexes without checking them.
	if err := errors.Join(fts5.Register(c), rtree.Register(c)); err != nil {
		return err
	}
	// The first use of a virtual table prepares its module's own statements,
	// writes included, which readOnly would refuse. So connect them all now.
	// Errors are left for the checks to report.
	for _, name := range virtualTables(c) {
		if stmt, _, err := c.Prepare("SELECT 1 FROM " + quoteIdent(name)); err == nil {
			_ = stmt.Close()
		}
	}
	return c.SetAuthorizer(readOnly)
}

// virtualTables names the virtual tables in the main database.
func virtualTables(c *sqlite3.Conn) []string {
	stmt, _, err := c.Prepare("SELECT name FROM sqlite_schema WHERE type = 'table' AND rootpage = 0")
	if err != nil {
		return nil
	}
	defer func() { _ = stmt.Close() }()
	var names []string
	for stmt.Step() {
		names = append(names, stmt.ColumnText(0))
	}
	return names
}

// readPragmas are the pragmas that take an argument and only read.
var readPragmas = map[string]bool{
	"foreign_key_check": true,
	"foreign_key_list":  true,
	"index_info":        true,
	"index_list":        true,
	"index_xinfo":       true,
	"integrity_check":   true,
	"quick_check":       true,
	"table_info":        true,
	"table_list":        true,
	"table_xinfo":       true,
}

// readOnly is a SQLite authorizer: SQLite asks it about every action while it
// compiles a statement, before anything runs. Only reading is allowed.
// query_only alone is not enough, because a statement can switch it off.
func readOnly(action sqlite3.AuthorizerActionCode, name, arg, _, _ string) sqlite3.AuthorizerReturnCode {
	switch action {
	case sqlite3.AUTH_SELECT, sqlite3.AUTH_READ, sqlite3.AUTH_FUNCTION, sqlite3.AUTH_RECURSIVE:
		return sqlite3.AUTH_OK
	case sqlite3.AUTH_PRAGMA:
		// Without an argument a pragma reports a setting; with one it
		// usually changes it.
		if arg == "" || readPragmas[strings.ToLower(name)] {
			return sqlite3.AUTH_OK
		}
	}
	return sqlite3.AUTH_DENY
}

// checkIntegrity runs PRAGMA integrity_check. It passes only when SQLite
// returns exactly one row reading "ok".
func checkIntegrity(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("integrity check could not run: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var problems []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("integrity check could not run: %w", err)
		}
		problems = append(problems, s)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("integrity check could not run: %w", err)
	}
	if len(problems) == 1 && problems[0] == "ok" {
		return nil
	}
	if len(problems) == 0 {
		return errors.New("integrity check returned nothing")
	}
	return fmt.Errorf("%d problem(s), first: %s", len(problems), truncate(problems[0], 200))
}

// checkForeignKeys runs PRAGMA foreign_key_check and fails if any row breaks
// a foreign key. Only table names are reported, never row data.
func checkForeignKeys(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("foreign key check could not run: %w", err)
	}
	defer func() { _ = rows.Close() }()
	count := 0
	tables := map[string]bool{}
	for rows.Next() {
		var table, parent string
		var rowid, fkid sql.NullInt64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return fmt.Errorf("foreign key check could not run: %w", err)
		}
		count++
		tables[table] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("foreign key check could not run: %w", err)
	}
	if count == 0 {
		return nil
	}
	return fmt.Errorf("%d row(s) break foreign keys, in tables: %s", count, strings.Join(sortedKeys(tables), ", "))
}

// countRows returns the number of rows in table.
func countRows(ctx context.Context, db *sql.DB, table string) (int64, error) {
	var n int64
	q := "SELECT count(*) FROM " + quoteIdent(table) // #nosec G202 -- the table name is quoted as an identifier.
	if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// quoteIdent quotes a SQLite identifier, doubling any embedded quotes.
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

var errEmptyQuery = errors.New("the query is empty or only a comment (in YAML, > joins lines, so a -- comment hides what follows it; use | instead)")

// eachRow runs query and calls row with the values of every row, as SQLite
// stores them: int64, float64, string, []byte or nil. database/sql would turn
// some into a bool or a time, depending on the type a column was declared
// with, and it crashes on a query without a statement. columns is called
// first, with how many there are.
func eachRow(ctx context.Context, db *sql.DB, query string, columns func(n int) error, row func(values []any) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return conn.Raw(func(dc any) error {
		raw, ok := dc.(driver.Conn)
		if !ok {
			return errors.New("unexpected SQLite driver")
		}
		c := raw.Raw()
		defer c.SetInterrupt(c.SetInterrupt(ctx))
		stmt, err := prepareOne(c, query)
		if err != nil {
			return err
		}
		defer func() { _ = stmt.Close() }()
		if err := columns(stmt.ColumnCount()); err != nil {
			return err
		}
		for stmt.Step() {
			values := make([]any, stmt.ColumnCount())
			if err := stmt.Columns(values...); err != nil {
				return err
			}
			if err := row(values); err != nil {
				return err
			}
		}
		// An error here means that not every row was seen.
		return stmt.Err()
	})
}

// prepareOne compiles query, which must be exactly one statement.
func prepareOne(c *sqlite3.Conn, query string) (*sqlite3.Stmt, error) {
	stmt, tail, err := c.Prepare(query)
	if err != nil {
		return nil, err
	}
	if stmt == nil {
		return nil, errEmptyQuery
	}
	next, _, err := c.Prepare(tail)
	if next != nil {
		_ = next.Close()
	}
	if next != nil || err != nil {
		_ = stmt.Close()
		return nil, errors.New("the query must be one statement")
	}
	return stmt, nil
}

// singleValue runs query and returns its only value, as SQLite stores it. It
// fails unless the query returns exactly one row with exactly one column.
func singleValue(ctx context.Context, db *sql.DB, query string) (any, error) {
	var value any
	rows := 0
	err := eachRow(ctx, db, query, oneColumn, func(values []any) error {
		if rows++; rows > 1 {
			return errors.New("query returned more than one row, expected one")
		}
		value = values[0]
		return nil
	})
	if err == nil && rows == 0 {
		err = errors.New("query returned no rows, expected one")
	}
	if err != nil {
		return nil, err
	}
	return value, nil
}

func oneColumn(n int) error {
	if n != 1 {
		return fmt.Errorf("query must return exactly one column, got %d", n)
	}
	return nil
}

// singleTime is singleValue for a timestamp. It lets the driver read the
// value first, which knows more ways to write a time in a column that was
// declared as one.
func singleTime(ctx context.Context, db *sql.DB, query string) (any, error) {
	stored, err := singleValue(ctx, db, query)
	if err != nil {
		return nil, err
	}
	var v any
	if err := db.QueryRowContext(ctx, query).Scan(&v); err != nil {
		return nil, err
	}
	if t, ok := v.(time.Time); ok {
		return t, nil
	}
	return stored, nil
}

// checkListed compares a files backup with the files that query lists: a path
// in the first column and, if there is a second one, a size or a SHA-256.
func checkListed(ctx context.Context, db *sql.DB, query string, set *files.Set) (string, error) {
	check := set.NewListCheck()
	err := eachRow(ctx, db, query, func(n int) error {
		if n != 1 && n != 2 {
			return fmt.Errorf("query must return a path and, if known, a size or SHA-256; got %d columns", n)
		}
		return nil
	}, func(values []any) error {
		if len(values) == 1 {
			check.Row(values[0])
		} else {
			check.RowWithProof(values[0], values[1])
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return check.Result()
}

// compareExpect checks a query result against the expected value. Text
// results are never echoed, because they may be row data.
func compareExpect(got any, want config.Scalar) error {
	if want.IsInt {
		n, ok := got.(int64)
		if !ok {
			return fmt.Errorf("expected the whole number %d, got %s", want.Int, describeType(got))
		}
		if n != want.Int {
			return fmt.Errorf("got %d, want %d", n, want.Int)
		}
		return nil
	}
	var s string
	switch v := got.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("expected text, got %s", describeType(got))
	}
	if s != want.String {
		return errors.New("got a different text value (text values are not shown in reports)")
	}
	return nil
}

func describeType(v any) string {
	switch v.(type) {
	case nil:
		return "NULL"
	case int64:
		return "a whole number"
	case float64:
		return "a decimal number"
	case string, []byte:
		return "text"
	default:
		return fmt.Sprintf("a %T", v)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
