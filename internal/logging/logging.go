// Package logging puts a full timestamp with its time zone on every server log line, for example
// 2026-12-28T18:13:00.123-08:00[America/Los_Angeles].
//
// The zone is PASTEFY_LOG_TIMEZONE (an IANA name) when set, otherwise the server's own zone. Use that variable rather
// than changing TZ: stored times are read in the server's zone, so changing TZ on an existing install shifts every
// stored time.
package logging

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

var (
	mu   sync.Mutex
	zone           = time.Local
	out  io.Writer = os.Stderr
)

// Install sets the log zone from PASTEFY_LOG_TIMEZONE and routes the standard logger through the zoned writer. It
// reports an invalid zone as a CONFIG ERROR.
func Install() {
	configured := os.Getenv("PASTEFY_LOG_TIMEZONE")
	bad := false
	if strings.TrimSpace(configured) != "" {
		name := strings.TrimSpace(config.Unquote(strings.TrimSpace(configured)))
		if timefmt.IsValidZone(name) {
			if loc, err := time.LoadLocation(name); err == nil {
				zone = loc
			}
		} else {
			bad = true
		}
	}
	log.SetFlags(0)
	log.SetOutput(Writer())
	if bad {
		clean := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '?'
			}
			return r
		}, strings.TrimSpace(configured))
		log.Printf("CONFIG ERROR: PASTEFY_LOG_TIMEZONE=%q isn't valid (expected an IANA time zone name such as America/Los_Angeles). Using the default instead: the server's time zone (%s).", clean, ZoneName())
	}
}

// Zone returns the log time zone.
func Zone() *time.Location { return zone }

// ZoneName is the zone's IANA name, or its abbreviation when the server zone has no name.
func ZoneName() string {
	name := zone.String()
	if name == "Local" {
		if tz := os.Getenv("TZ"); tz != "" {
			return strings.TrimPrefix(tz, ":")
		}
		if target, err := os.Readlink("/etc/localtime"); err == nil {
			if i := strings.Index(target, "zoneinfo/"); i >= 0 {
				return target[i+len("zoneinfo/"):]
			}
		}
		n, _ := time.Now().Zone()
		return n
	}
	return name
}

// Now formats the current time for a log line.
func Now() string {
	t := time.Now().In(zone)
	return t.Format("2006-01-02T15:04:05.000Z07:00") + "[" + ZoneName() + "]"
}

type prefixWriter struct {
	mu          sync.Mutex
	atLineStart bool
}

// Writer returns a writer that prefixes every line with the zoned timestamp and writes to standard error.
func Writer() io.Writer { return shared }

var shared = &prefixWriter{atLineStart: true}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	mu.Lock()
	target := out
	mu.Unlock()
	n := len(p)
	var buf bytes.Buffer
	for len(p) > 0 {
		var seg []byte
		if i := bytes.IndexByte(p, '\n'); i < 0 {
			seg, p = p, nil
		} else {
			seg, p = p[:i+1], p[i+1:]
		}
		if w.atLineStart {
			buf.WriteString(Now() + " ")
		}
		buf.Write(seg)
		w.atLineStart = seg[len(seg)-1] == '\n'
	}
	if _, err := target.Write(buf.Bytes()); err != nil {
		return 0, err
	}
	return n, nil
}

// Printf writes one log line.
func Printf(format string, args ...any) { log.Printf(format, args...) }

// Println writes one log line.
func Println(args ...any) { log.Println(args...) }

// SetOutput changes where log lines go (tests).
func SetOutput(w io.Writer) {
	mu.Lock()
	out = w
	mu.Unlock()
}

// Errorf logs an error line; it never includes secrets because callers pass only names and messages.
func Errorf(format string, args ...any) { log.Print("ERROR " + fmt.Sprintf(format, args...)) }
