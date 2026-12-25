package files

import (
	"strings"
	"testing"
)

func TestListCheck(t *testing.T) {
	s := testStore(t, roomy)
	if err := put(s, "a", "docs/b", "docs/secret name", "folder/"); err != nil {
		t.Fatal(err)
	}
	set, err := s.finish()
	if err != nil {
		t.Fatal(err)
	}
	const sumA = "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb"
	other := strings.Repeat("0", 64)
	type row []any
	for _, tt := range []struct {
		name       string
		rows       []row
		note, fail string
	}{
		{"names", []row{{"a"}, {"docs/b"}}, "2 listed file(s) found, by name only", ""},
		{"names written differently", []row{{"./a"}, {"docs//b"}, {[]byte("a")}}, "3 listed file(s) found", ""},
		{"sizes", []row{{"a", int64(1)}, {"docs/b", int64(6)}}, "with the right size", ""},
		{"checksums", []row{{"a", sumA}, {"a", strings.ToUpper(sumA)}}, "2 listed file(s) found, with the right SHA-256", ""},
		{"both", []row{{"a", sumA}, {"docs/b", int64(6)}}, "1 with the right SHA-256 and 1 with the right size", ""},

		{"nothing listed", nil, "", "lists no files"},
		{"missing", []row{{"a"}, {"docs/secret"}}, "", "of 2 listed file(s): 1 missing"},
		{"missing, with a checksum", []row{{"docs/secret", sumA}}, "", "1 missing"},
		{"other case", []row{{"A"}}, "", "1 missing"},
		{"a folder", []row{{"folder"}}, "", "1 missing"},
		{"cut off", []row{{"a", int64(2)}}, "", "1 of another size"},
		{"changed", []row{{"a", other}}, "", "1 with another checksum"},
		{"no path", []row{{nil}, {""}, {int64(7)}}, "", "3 listed without a path"},
		{"outside", []row{{"/etc/passwd"}, {"../secret"}}, "", "2 listed with a path that cannot be"},
		{"no proof", []row{{"a", nil}}, "", "1 listed without a size or checksum"},
		{"MD5", []row{{"a", strings.Repeat("0", 32)}}, "", "not a size or a SHA-256"},
		{"odd proofs", []row{{"a", 1.5}, {"a", ""}, {"a", "1"}, {"a", strings.Repeat("g", 64)}, {"a", []byte(sumA)}}, "", "5 listed with something"},
		{"several", []row{{"a", sumA}, {"x", sumA}, {"docs/b", int64(1)}}, "", "of 3 listed file(s): 1 missing from the backup, 1 of another size"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := set.NewListCheck()
			for _, r := range tt.rows {
				if len(r) == 1 {
					c.Row(r[0])
				} else {
					c.RowWithProof(r[0], r[1])
				}
			}
			note, err := c.Result()
			if tt.fail == "" {
				if err != nil || !strings.Contains(note, tt.note) {
					t.Errorf("got %q, %v; want %q", note, err, tt.note)
				}
				return
			}
			wantError(t, err, tt.fail)
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("the error has a name: %v", err)
			}
		})
	}
}
