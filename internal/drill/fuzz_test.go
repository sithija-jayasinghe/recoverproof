package drill

import (
	"testing"
	"time"
)

// FuzzParseText checks that no freshness value crashes the timestamp
// parser and that an accepted timestamp is always in UTC.
func FuzzParseText(f *testing.F) {
	for _, s := range []string{"2026-12-21 10:00:00", "2026-12-21T10:00:00Z", "2026-12-21T10:00:00+05:30", "2026-12-21", "", "not a time"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ts, err := parseTimestamp(s)
		if err == nil && ts.Location() != time.UTC {
			t.Fatalf("parseTimestamp(%q) = %v, not UTC", s, ts)
		}
		tb, errb := parseTimestamp([]byte(s))
		if (err == nil) != (errb == nil) || !tb.Equal(ts) {
			t.Fatalf("text and bytes disagree for %q: %v %v / %v %v", s, ts, err, tb, errb)
		}
	})
}
