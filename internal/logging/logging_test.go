package logging

import (
	"bytes"
	"errors"
	"log"
	"regexp"
	"strings"
	"testing"
	"time"
)

// setup sends log lines to a buffer with a fixed zone and restores the package's and the standard logger's state
// afterwards.
func setup(t *testing.T, loc *time.Location) *bytes.Buffer {
	t.Helper()
	prevZone, prevLogOut, prevFlags := zone, log.Writer(), log.Flags()
	mu.Lock()
	prevOut := out
	mu.Unlock()
	t.Cleanup(func() {
		zone = prevZone
		SetOutput(prevOut)
		log.SetOutput(prevLogOut)
		log.SetFlags(prevFlags)
		shared.mu.Lock()
		shared.atLineStart = true
		shared.mu.Unlock()
	})
	zone = loc
	shared.mu.Lock()
	shared.atLineStart = true
	shared.mu.Unlock()
	var buf bytes.Buffer
	SetOutput(&buf)
	return &buf
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("time zone data for %s isn't available: %v", name, err)
	}
	return loc
}

// stamp matches one zoned timestamp and the space after it, for example
// 2026-12-29T16:53:14.462-08:00[America/Los_Angeles] .
func stamp(offset, zoneName string) string {
	return `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}` + offset + `\[` + regexp.QuoteMeta(zoneName) + `\] `
}

func TestNow(t *testing.T) {
	tests := []struct {
		zone   string
		offset string
	}{
		{"America/Los_Angeles", `-0[78]:00`},
		{"Asia/Tokyo", `\+09:00`},
		{"Asia/Kolkata", `\+05:30`},
		{"UTC", `Z`},
	}
	for _, tt := range tests {
		t.Run(tt.zone, func(t *testing.T) {
			setup(t, mustZone(t, tt.zone))
			re := regexp.MustCompile(`^` + stamp(tt.offset, tt.zone) + `$`)
			if got := Now(); !re.MatchString(got + " ") {
				t.Errorf("Now() = %q, want a match for %s", got, re)
			}
			if Zone().String() != tt.zone || ZoneName() != tt.zone {
				t.Errorf("Zone %q, ZoneName %q", Zone(), ZoneName())
			}
		})
	}
}

func TestNowUsesCurrentTime(t *testing.T) {
	setup(t, time.UTC)
	before := time.Now().UTC().Add(-time.Second)
	got, err := time.Parse("2006-01-02T15:04:05.000Z07:00", strings.TrimSuffix(Now(), "[UTC]"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Before(before) || got.After(time.Now().UTC().Add(time.Second)) {
		t.Errorf("Now() is %v, not the current time", got)
	}
}

func TestZoneNameLocal(t *testing.T) {
	// time.Local is named "Local" when TZ wasn't set at start-up; a fixed zone with that name takes the same branch
	// without depending on how the test process was started
	setup(t, time.FixedZone("Local", 0))
	t.Setenv("TZ", ":Europe/Berlin")
	if got := ZoneName(); got != "Europe/Berlin" {
		t.Errorf("with TZ=:Europe/Berlin got %q", got)
	}
	t.Setenv("TZ", "America/New_York")
	if got := ZoneName(); got != "America/New_York" {
		t.Errorf("with TZ=America/New_York got %q", got)
	}
	t.Setenv("TZ", "")
	if got := ZoneName(); got == "" || got == "Local" {
		t.Errorf("without TZ got %q, want the zone from /etc/localtime or its abbreviation", got)
	}
}

func TestWriterPrefixesEveryLine(t *testing.T) {
	la := mustZone(t, "America/Los_Angeles")
	p := stamp(`-0[78]:00`, "America/Los_Angeles")
	tests := []struct {
		name   string
		writes []string
		want   string // regexp, with P standing for the prefix
	}{
		{"one line", []string{"hello\n"}, `P hello\n`},
		{"multi-line write", []string{"a\nb\nc\n"}, `P a\nP b\nP c\n`},
		{"partial writes join one line", []string{"par", "tial", " line\n"}, `P partial line\n`},
		{"line split across writes", []string{"x\ny", "z\nw\n"}, `P x\nP yz\nP w\n`},
		{"empty lines", []string{"\n\n"}, `P \nP \n`},
		{"no trailing newline", []string{"tail"}, `P tail`},
		{"empty write", []string{""}, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := setup(t, la)
			for _, w := range tt.writes {
				n, err := Writer().Write([]byte(w))
				if err != nil || n != len(w) {
					t.Fatalf("Write(%q) = %d, %v", w, n, err)
				}
			}
			re := regexp.MustCompile(`^` + strings.ReplaceAll(tt.want, "P ", p) + `$`)
			if !re.MatchString(buf.String()) {
				t.Errorf("output %q doesn't match %s", buf.String(), re)
			}
		})
	}
}

type failWriter struct{}

func (failWriter) Write(p []byte) (int, error) { return 0, errors.New("disk full") }

func TestWriterError(t *testing.T) {
	setup(t, time.UTC)
	SetOutput(failWriter{})
	n, err := Writer().Write([]byte("x\n"))
	if n != 0 || err == nil || err.Error() != "disk full" {
		t.Errorf("got %d, %v", n, err)
	}
}

func TestInstall(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		start    *time.Location
		wantZone string
		offset   string
		errLine  string // "" when no CONFIG ERROR is expected
	}{
		{"valid zone", "Asia/Tokyo", time.UTC, "Asia/Tokyo", `\+09:00`, ""},
		{"double-quoted zone", `"Asia/Tokyo"`, time.UTC, "Asia/Tokyo", `\+09:00`, ""},
		{"single-quoted zone with spaces", ` 'Asia/Kolkata' `, time.UTC, "Asia/Kolkata", `\+05:30`, ""},
		{"unset keeps the zone", "", time.UTC, "UTC", `Z`, ""},
		{"blank keeps the zone", "   ", time.UTC, "UTC", `Z`, ""},
		{"unknown zone", "Mars/Olympus", time.UTC, "UTC", `Z`,
			`CONFIG ERROR: PASTEFY_LOG_TIMEZONE="Mars/Olympus" isn't valid (expected an IANA time zone name such as America/Los_Angeles). Using the default instead: the server's time zone (UTC).`},
		{"Local is refused", "Local", time.UTC, "UTC", `Z`,
			`CONFIG ERROR: PASTEFY_LOG_TIMEZONE="Local" isn't valid (expected an IANA time zone name such as America/Los_Angeles). Using the default instead: the server's time zone (UTC).`},
		{"control characters are masked", "Bad\x01Zone", time.UTC, "UTC", `Z`,
			`CONFIG ERROR: PASTEFY_LOG_TIMEZONE="Bad?Zone" isn't valid (expected an IANA time zone name such as America/Los_Angeles). Using the default instead: the server's time zone (UTC).`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.wantZone != "UTC" {
				mustZone(t, tt.wantZone)
			}
			buf := setup(t, tt.start)
			t.Setenv("PASTEFY_LOG_TIMEZONE", tt.env)
			log.SetFlags(log.LstdFlags | log.Lshortfile)
			Install()
			if Zone().String() != tt.wantZone {
				t.Errorf("zone %q, want %q", Zone(), tt.wantZone)
			}
			if log.Flags() != 0 {
				t.Errorf("standard logger flags %d, want 0", log.Flags())
			}
			if log.Writer() != Writer() {
				t.Error("standard logger doesn't write through the zoned writer")
			}
			p := stamp(tt.offset, tt.wantZone)
			got := buf.String()
			if tt.errLine == "" {
				if got != "" {
					t.Errorf("unexpected output %q", got)
				}
			} else if !regexp.MustCompile(`^` + p + regexp.QuoteMeta(tt.errLine) + "\n$").MatchString(got) {
				t.Errorf("output %q, want the CONFIG ERROR line %q", got, tt.errLine)
			}
			buf.Reset()
			log.Printf("after install")
			if !regexp.MustCompile(`^` + p + "after install\n$").MatchString(buf.String()) {
				t.Errorf("log line %q", buf.String())
			}
		})
	}
}

func TestPrintHelpers(t *testing.T) {
	buf := setup(t, time.UTC)
	log.SetFlags(0)
	log.SetOutput(Writer())
	p := stamp(`Z`, "UTC")
	Printf("count=%d", 3)
	Println("a", 1, true)
	Errorf("saving %s failed: %v", "paste", errors.New("locked"))
	Printf("two\nlines")
	want := `^` + p + "count=3\n" + p + "a 1 true\n" + p + "ERROR saving paste failed: locked\n" + p + "two\n" + p + "lines\n$"
	if !regexp.MustCompile(want).MatchString(buf.String()) {
		t.Errorf("output %q", buf.String())
	}
}

func TestWriterConcurrentLines(t *testing.T) {
	buf := setup(t, time.UTC)
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			for j := 0; j < 50; j++ {
				Writer().Write([]byte("line\n"))
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
	re := regexp.MustCompile(`^` + stamp(`Z`, "UTC") + "line$")
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 400 {
		t.Fatalf("%d lines, want 400", len(lines))
	}
	for _, l := range lines {
		if !re.MatchString(l) {
			t.Fatalf("line %q", l)
		}
	}
}
