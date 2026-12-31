package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

// errName returns the httpx error name, "" for nil, or the error text.
func errName(err error) string {
	if err == nil {
		return ""
	}
	var he *httpx.Error
	if errors.As(err, &he) {
		return fmt.Sprintf("%d %s", he.Status, he.Name)
	}
	return err.Error()
}

func TestErrorBodies(t *testing.T) {
	if got := errName(validationError()); got != "400 ValidationException" {
		t.Errorf("validationError = %s", got)
	}
	if got := errName(wrongTypeError()); got != "400 MapperWrongTypeException" {
		t.Errorf("wrongTypeError = %s", got)
	}
	var he *httpx.Error
	if errors.As(validationError(), &he) && he.Message != "" {
		t.Error("validation errors carry no message, as in the Java server")
	}
}

func TestReadBody(t *testing.T) {
	cases := []struct {
		name, contentType, body string
		wantErr                 string
		wantKeys                int
	}{
		{"object", "application/json", `{"a":"1","b":2}`, "", 2},
		{"empty body is an empty object", "application/json", "", "", 0},
		{"whitespace body", "application/json", "  \n", "", 0},
		{"null", "application/json", "null", "", 0},
		{"form data", "application/x-www-form-urlencoded", "username=alice&password=pw", "", 2},
		{"broken JSON", "application/json", `{"a":`, "400 ", 0},
		{"array", "application/json", `[1]`, "400 ", 0},
		{"string", "application/json", `"x"`, "400 ", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			b, err := readBody(&httpx.Ctx{W: httptest.NewRecorder(), R: req})
			got := errName(err)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("error %s", got)
				}
				if b == nil || len(b) != tc.wantKeys {
					t.Errorf("body %v, want %d keys", b, tc.wantKeys)
				}
				return
			}
			if !strings.HasPrefix(got, tc.wantErr) {
				t.Errorf("error %q, want prefix %q", got, tc.wantErr)
			}
			var he *httpx.Error
			if errors.As(err, &he) && he.Message != "" {
				t.Errorf("parse errors carry no message, got %q", he.Message)
			}
		})
	}
}

func parseBody(t *testing.T, s string) body {
	t.Helper()
	var b body
	if err := json.Unmarshal([]byte(s), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBodyStr(t *testing.T) {
	b := parseBody(t, `{"s":"text","e":"","n":null,"num":12.5,"t":true,"f":false,"o":{},"a":[],"esc":"a\"b\u00e9"}`)
	cases := []struct {
		key     string
		want    *string
		wantErr string
	}{
		{"s", ptr("text"), ""},
		{"e", ptr(""), ""},
		{"n", nil, ""},
		{"missing", nil, ""},
		{"num", ptr("12.5"), ""},
		{"t", ptr("true"), ""},
		{"f", ptr("false"), ""},
		{"esc", ptr("a\"bé"), ""},
		{"o", nil, "400 MapperWrongTypeException"},
		{"a", nil, "400 MapperWrongTypeException"},
	}
	for _, tc := range cases {
		got, err := b.str(tc.key)
		if errName(err) != tc.wantErr {
			t.Errorf("str(%q) error %q, want %q", tc.key, errName(err), tc.wantErr)
			continue
		}
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Errorf("str(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestBodyRequired(t *testing.T) {
	b := parseBody(t, `{"s":"text","e":"","n":null,"num":0,"o":{},"sp":" "}`)
	cases := []struct {
		key, want, wantErr string
	}{
		{"s", "text", ""},
		{"num", "0", ""},
		{"sp", " ", ""},
		{"e", "", "400 ValidationException"},
		{"n", "", "400 ValidationException"},
		{"missing", "", "400 ValidationException"},
		{"o", "", "400 MapperWrongTypeException"},
	}
	for _, tc := range cases {
		got, err := b.required(tc.key)
		if got != tc.want || errName(err) != tc.wantErr {
			t.Errorf("required(%q) = %q, %q; want %q, %q", tc.key, got, errName(err), tc.want, tc.wantErr)
		}
	}
}

func TestBodyRequireAll(t *testing.T) {
	b := parseBody(t, `{"a":"x","b":1,"c":{},"e":"","n":null,"sp":" "}`)
	cases := []struct {
		keys    []string
		wantErr string
	}{
		{nil, ""},
		{[]string{"a", "b"}, ""},
		{[]string{"c"}, ""}, // types are checked later, as in Java
		{[]string{"sp"}, ""},
		{[]string{"a", "e"}, "400 ValidationException"},
		{[]string{"n"}, "400 ValidationException"},
		{[]string{"a", "missing"}, "400 ValidationException"},
	}
	for _, tc := range cases {
		if got := errName(b.requireAll(tc.keys...)); got != tc.wantErr {
			t.Errorf("requireAll(%v) = %q, want %q", tc.keys, got, tc.wantErr)
		}
	}
}

func TestBodyBoolean(t *testing.T) {
	b := parseBody(t, `{"t":true,"f":false,"n":null,"st":"TRUE","sf":"yes","one":1,"zero":0,"neg":-0.5,"o":{},"a":[1]}`)
	cases := []struct {
		key     string
		want    bool
		wantErr string
	}{
		{"t", true, ""},
		{"f", false, ""},
		{"n", false, ""},
		{"missing", false, ""},
		{"st", true, ""},
		{"sf", false, ""},
		{"one", true, ""},
		{"zero", false, ""},
		{"neg", true, ""},
		{"o", false, "400 MapperWrongTypeException"},
		{"a", false, "400 MapperWrongTypeException"},
	}
	for _, tc := range cases {
		got, err := b.boolean(tc.key)
		if got != tc.want || errName(err) != tc.wantErr {
			t.Errorf("boolean(%q) = %v, %q; want %v, %q", tc.key, got, errName(err), tc.want, tc.wantErr)
		}
	}
	// Raw values that aren't valid JSON on their own
	raw := body{"bad": json.RawMessage(`"unterminated`), "badnum": json.RawMessage(`1x`), "empty": json.RawMessage(``)}
	if _, err := raw.boolean("bad"); errName(err) != "400 MapperWrongTypeException" {
		t.Errorf("bad string: %q", errName(err))
	}
	if _, err := raw.boolean("badnum"); errName(err) != "400 MapperWrongTypeException" {
		t.Errorf("bad number: %q", errName(err))
	}
	if v, err := raw.boolean("empty"); v || err != nil {
		t.Errorf("empty raw value: %v, %v", v, err)
	}
	if _, err := raw.str("bad"); errName(err) != "400 MapperWrongTypeException" {
		t.Errorf("str of bad string: %q", errName(err))
	}
	if v, err := raw.str("empty"); v != nil || err != nil {
		t.Errorf("str of empty raw value: %v, %v", v, err)
	}
}

func TestNormalizeEmail(t *testing.T) {
	cases := map[string]string{
		"  Alice@Example.COM\t": "alice@example.com",
		"bob@example.com":       "bob@example.com",
		"\u00a0x@example.com":   "\u00a0x@example.com", // Java's trim only removes characters up to U+0020
		"ÜBER@example.com":      "über@example.com",
		"":                      "",
	}
	for in, want := range cases {
		if got := NormalizeEmail(in); got != want {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

// ---- limiter ----

// fakeClock drives Limiter.now in tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestLimiter(max int, window time.Duration) (*Limiter, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	l := NewLimiter(max, window)
	l.now = c.now
	return l, c
}

func TestLimiterSlidingWindow(t *testing.T) {
	l, c := newTestLimiter(3, 15*time.Minute)
	type step struct {
		advance time.Duration
		fail    bool
		blocked bool
	}
	steps := []step{
		{0, true, false},                // 1 failure at 0
		{5 * time.Minute, true, false},  // 2 at 5
		{5 * time.Minute, true, true},   // 3 at 10: blocked
		{4 * time.Minute, false, true},  // 14: still blocked
		{time.Minute, false, true},      // 15: the first failure is exactly at the cutoff, still counted
		{time.Second, false, false},     // 15:01: the first failure dropped, 2 left
		{0, true, true},                 // a new failure blocks again
		{5 * time.Minute, false, false}, // 20:01: the failure at 5 dropped
		{10 * time.Minute, false, false},
	}
	for i, s := range steps {
		c.advance(s.advance)
		if s.fail {
			l.RecordFailure("ip:a")
		}
		if got := l.IsBlocked("ip:a"); got != s.blocked {
			t.Fatalf("step %d: blocked = %v, want %v", i, got, s.blocked)
		}
	}
}

func TestLimiterKeysAreSeparate(t *testing.T) {
	l, _ := newTestLimiter(2, time.Hour)
	l.RecordFailure("ip:a")
	l.RecordFailure("ip:a")
	l.RecordFailure("user:a")
	cases := map[string]bool{"ip:a": true, "user:a": false, "ip:b": false, "": false}
	for key, want := range cases {
		if got := l.IsBlocked(key); got != want {
			t.Errorf("IsBlocked(%q) = %v, want %v", key, got, want)
		}
	}
	l.Reset("ip:a")
	l.Reset("never-seen")
	if l.IsBlocked("ip:a") {
		t.Error("blocked after reset")
	}
	// A limit of one blocks after the first failure
	one, _ := newTestLimiter(1, time.Minute)
	one.RecordFailure("k")
	if !one.IsBlocked("k") {
		t.Error("limit of one not applied")
	}
}

func TestLimiterMemoryGuard(t *testing.T) {
	l, _ := newTestLimiter(1, time.Hour)
	for i := 0; i <= 100_000; i++ {
		l.RecordFailure(fmt.Sprint("k", i))
	}
	if !l.IsBlocked("k0") {
		t.Fatal("k0 not blocked before the guard")
	}
	// The next new failure finds more than 100,000 keys and starts over
	l.RecordFailure("fresh")
	if l.IsBlocked("k0") {
		t.Error("old keys kept past the memory guard")
	}
	if !l.IsBlocked("fresh") {
		t.Error("the failure that tripped the guard was lost")
	}
}

func TestLimiterConcurrent(t *testing.T) {
	l, c := newTestLimiter(1000, time.Hour)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				l.RecordFailure("shared")
				l.IsBlocked("shared")
				if i%50 == 0 {
					l.Reset(fmt.Sprint("other", g))
				}
			}
		}()
	}
	wg.Wait()
	c.advance(time.Minute)
	l.mu.Lock()
	n := len(l.failures["shared"])
	l.mu.Unlock()
	if n != 800 {
		t.Errorf("%d failures recorded, want 800", n)
	}
	if l.IsBlocked("shared") {
		t.Error("blocked below the limit")
	}
}

func TestNewLocalLimits(t *testing.T) {
	l := NewLocal(nil)
	cases := []struct {
		name   string
		lim    *Limiter
		max    int
		window time.Duration
	}{
		{"sign-in per address", l.IPLimiter, 20, 15 * time.Minute},
		{"sign-in per username", l.UserLimiter, 10, 15 * time.Minute},
		{"registration per address", l.RegistrationLimiter, 10, time.Hour},
		{"reset per address", l.ResetIPLimiter, 10, time.Hour},
		{"reset per email", l.ResetEmailLimiter, 3, time.Hour},
	}
	for _, tc := range cases {
		if tc.lim.maxFailures != tc.max || tc.lim.window != tc.window {
			t.Errorf("%s: %d in %v, want %d in %v", tc.name, tc.lim.maxFailures, tc.lim.window, tc.max, tc.window)
		}
	}
}
