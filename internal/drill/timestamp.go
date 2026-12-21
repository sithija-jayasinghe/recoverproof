package drill

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// textLayouts are the timestamp formats accepted from a freshness query.
// Layouts without a time zone are read as UTC.
var textLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// msThreshold: whole numbers at or above this are read as Unix milliseconds
// rather than seconds (as seconds it would be the year 5138).
const msThreshold = 100_000_000_000

// parseTimestamp turns a freshness query result into a time.
//
// Accepted: SQLite text timestamps (ISO 8601 / RFC 3339, with or without a
// zone, UTC assumed when none), whole numbers as Unix seconds (or
// milliseconds when very large), decimal numbers as Unix seconds, and
// timestamps the driver already decoded.
func parseTimestamp(v any) (time.Time, error) {
	switch t := v.(type) {
	case nil:
		return time.Time{}, errors.New("the freshness query returned NULL (is the table empty?)")
	case time.Time:
		return t.UTC(), nil
	case int64:
		if t >= msThreshold {
			return time.UnixMilli(t).UTC(), nil
		}
		return time.Unix(t, 0).UTC(), nil
	case float64:
		sec := int64(t)
		return time.Unix(sec, int64((t-float64(sec))*1e9)).UTC(), nil
	case []byte:
		return parseText(string(t))
	case string:
		return parseText(t)
	default:
		return time.Time{}, fmt.Errorf("the freshness query returned %s, not a timestamp", describeType(v))
	}
}

func parseText(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range textLayouts {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("the freshness query returned text that is not a recognised timestamp (use ISO 8601, such as 2026-12-21 10:00:00)")
}
