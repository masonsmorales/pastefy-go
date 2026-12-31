package timefmt

import (
	"testing"
	"time"
)

func TestISO(t *testing.T) {
	ts := time.Date(2026, 12, 29, 18, 13, 0, 0, time.FixedZone("PST", -8*3600))
	if got := ISO(ts); got != "2026-12-30T02:13:00Z" {
		t.Errorf("got %s", got)
	}
	if got := ISO(ts.Add(120 * time.Millisecond)); got != "2026-12-30T02:13:00.120Z" {
		t.Errorf("millis: got %s", got)
	}
	if ISOPtr(nil) != nil {
		t.Error("nil should stay nil")
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"2031-01-02T03:04:05Z":      "2031-01-02T03:04:05Z",
		"2031-01-01T19:04:05-08:00": "2031-01-02T03:04:05Z",
		"2031-01-02T03:04Z":         "2031-01-02T03:04:00Z",
	} {
		got, ok := Parse(in)
		if !ok || ISO(got) != want {
			t.Errorf("%s: got %s %v", in, ISO(got), ok)
		}
	}
	local, ok := Parse("2031-01-02 03:04:05")
	if !ok || !local.Equal(time.Date(2031, 1, 2, 3, 4, 5, 0, time.Local)) {
		t.Errorf("legacy form: %v %v", local, ok)
	}
	if _, ok := Parse("2031-01-02 03:04"); !ok {
		t.Error("legacy form without seconds")
	}
	for _, bad := range []string{"", "not a date at all!", "2031-13-40"} {
		if _, ok := Parse(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestIsValidZone(t *testing.T) {
	for _, z := range []string{"America/Los_Angeles", "Asia/Kolkata", "UTC", "Europe/Berlin"} {
		if !IsValidZone(z) {
			t.Errorf("%s refused", z)
		}
	}
	for _, z := range []string{"", "Mars/Olympus", "Local", "EST", "../etc/passwd", "/etc/localtime", "posixrules"} {
		if IsValidZone(z) {
			t.Errorf("%s accepted", z)
		}
	}
}
