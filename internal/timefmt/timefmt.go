// Package timefmt formats and reads the times Pastefy's API uses.
//
// Timestamps in API responses are ISO-8601 instants in UTC (for example 2026-12-29T02:13:00Z), so a client in any
// time zone reads the same moment.
package timefmt

import (
	"strings"
	"time"
)

// ISO formats t as an ISO-8601 instant in UTC. Fractions of a second are written only when present, as Java's
// Instant.toString() does (in groups of three digits).
func ISO(t time.Time) string {
	t = t.UTC()
	ns := t.Nanosecond()
	switch {
	case ns == 0:
		return t.Format("2006-01-02T15:04:05Z")
	case ns%1_000_000 == 0:
		return t.Format("2006-01-02T15:04:05.000Z")
	case ns%1_000 == 0:
		return t.Format("2006-01-02T15:04:05.000000Z")
	default:
		return t.Format("2006-01-02T15:04:05.000000000Z")
	}
}

// ISOPtr formats a nullable time; nil gives nil.
func ISOPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := ISO(*t)
	return &s
}

// Parse reads a client-supplied time: an ISO-8601 time with an offset or Z (2026-12-30T02:00:00Z,
// 2026-12-29T18:00:00-08:00), or the older zoneless "yyyy-MM-dd HH:mm[:ss]" form, which is read in the server's time
// zone. It returns false when the value can't be read.
func Parse(value string) (time.Time, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, false
	}
	v = strings.ReplaceAll(v, " ", "T")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	local := v
	if len(local) == 16 {
		local += ":00"
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05.999999999", local, time.Local); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// IsValidZone reports whether zone is an IANA time zone name such as America/Los_Angeles.
func IsValidZone(zone string) bool {
	if zone == "" || len(zone) > 64 || zone == "Local" || strings.HasPrefix(zone, "/") || strings.Contains(zone, "..") {
		return false
	}
	_, err := time.LoadLocation(zone)
	return err == nil
}
