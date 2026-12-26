package drill

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
)

func text(s string) config.Scalar  { return config.Scalar{Set: true, String: s} }
func number(n int64) config.Scalar { return config.Scalar{Set: true, IsInt: true, Int: n} }

// Values are compared as they are stored, whatever a column's declared type.
func TestExpectStoredValues(t *testing.T) {
	db := openDB(t,
		`CREATE TABLE v (yes BOOLEAN, no BOOLEAN, two BOOLEAN, day DATE, at DATETIME, iso VARCHAR(40), num INTEGER, real REAL, bin BLOB, empty BLOB, blank TEXT)`,
		`INSERT INTO v VALUES (1, 0, 2, '2026-12-26', '2026-12-26 10:00:00', '2026-12-26T10:00:00Z', 7, 1.5, x'6162', x'', NULL)`)
	for _, tt := range []struct {
		query string
		want  config.Scalar
		fail  string
	}{
		{"SELECT yes FROM v", number(1), ""},
		{"SELECT no FROM v", number(0), ""},
		{"SELECT two FROM v", number(2), ""},
		{"SELECT yes FROM v", number(0), "got 1, want 0"},
		{"SELECT day FROM v", text("2026-12-26"), ""},
		{"SELECT at FROM v", text("2026-12-26 10:00:00"), ""},
		{"SELECT iso FROM v", text("2026-12-26T10:00:00Z"), ""},
		{"SELECT iso FROM v", text("2026-12-26"), "a different text value"},
		{"SELECT num FROM v;", number(7), ""},
		{"SELECT num FROM v; -- done", number(7), ""},
		{"-- first\nSELECT num FROM v", number(7), ""},
		{"SELECT bin FROM v", text("ab"), ""},
		{"SELECT empty FROM v", text(""), ""},
		{"SELECT real FROM v", number(1), "a decimal number"},
		{"SELECT blank FROM v", text(""), "NULL"},
		{"SELECT num FROM v WHERE 0", number(7), "no rows"},
		{"SELECT 1 UNION SELECT 2", number(1), "more than one row"},
		{"SELECT 1, 2", number(1), "exactly one column"},
		{"SELECT 1; SELECT 2", number(1), "one statement"},
		{"SELECT 1;; SELECT 2", number(1), "one statement"},
		{"SELECT 1; /* x */ ; SELECT 2", number(1), "one statement"},
		{"SELECT 1; nonsense", number(1), "one statement"},
	} {
		v, err := singleValue(context.Background(), db, tt.query)
		if err == nil {
			err = compareExpect(v, tt.want)
		}
		if tt.fail == "" && err != nil || tt.fail != "" && (err == nil || !strings.Contains(err.Error(), tt.fail)) {
			t.Errorf("%s: got %v, want %q", tt.query, err, tt.fail)
		}
	}
}

// A query without a statement once crashed the whole program.
func TestEmptyQueries(t *testing.T) {
	db := openDB(t, "CREATE TABLE f (path TEXT)")
	set := readFiles(t, map[string]string{"a": "x"})
	for _, q := range []string{"", " ", ";", ";;", "-- count them SELECT 1", "/* SELECT 1 */", "/* open"} {
		_, value := singleValue(context.Background(), db, q)
		_, at := singleTime(context.Background(), db, q)
		_, listed := checkListed(context.Background(), db, q, set)
		for _, err := range []error{value, at, listed} {
			if err == nil || !strings.Contains(err.Error(), "only a comment") {
				t.Errorf("%q: got %v", q, err)
			}
		}
	}
}

// Freshness still takes every way to write a time that it took before.
func TestSingleTime(t *testing.T) {
	want := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	for _, tt := range []struct{ kind, value string }{
		{"DATETIME", "'2026-12-26 10:00:00'"}, {"DATETIME", "'2026-12-26 10:00'"}, {"DATETIME", "'2026-12-26T10:00:00Z'"},
		{"DATETIME", "1798279200"}, {"DATETIME", "1798279200000"}, {"DATETIME", "2461400.9166666665"},
		{"TEXT", "'2026-12-26 10:00:00'"}, {"TEXT", "'2026-12-26T15:30:00+05:30'"}, {"INTEGER", "1798279200"}, {"INTEGER", "1798279200000"},
	} {
		db := openDB(t, "CREATE TABLE f (at "+tt.kind+")", "INSERT INTO f VALUES ("+tt.value+")")
		v, err := singleTime(context.Background(), db, "SELECT at FROM f")
		if err != nil {
			t.Errorf("%+v: %v", tt, err)
			continue
		}
		if got, err := parseTimestamp(v); err != nil || got.Sub(want).Abs() > time.Second {
			t.Errorf("%+v: got %v, %v", tt, got, err)
		}
	}
}

func TestListedStoredValues(t *testing.T) {
	db := openDB(t, "CREATE TABLE f (path VARCHAR(99), size BOOLEAN)", "INSERT INTO f VALUES ('2026-12-26T10:00:00Z', 1)")
	note, err := checkListed(context.Background(), db, "SELECT path, size FROM f", readFiles(t, map[string]string{"2026-12-26T10_00_00Z": "x"}))
	if err == nil || !strings.Contains(err.Error(), "1 missing") {
		t.Errorf("a path that looks like a time is still a path: got %q, %v", note, err)
	}
}
