package auth

import (
	"strings"
	"testing"
	"time"
)

// Made by the Java server's PasswordHasher (BouncyCastle) for "adminpass123".
const javaAdminHash = "$argon2id$v=19$m=19456,t=2,p=1$Se3seHksvUFuyXfcoYIxcQ$D5i1ARh5DMkDsvGIbMZ3vJUek1iU9OUiyiS00YJh3ys"

func ptr(s string) *string { return &s }

func TestVerifyJavaHash(t *testing.T) {
	if !VerifyPassword("adminpass123", ptr(javaAdminHash)) {
		t.Fatal("the Java server's hash of adminpass123 was not accepted")
	}
	if VerifyPassword("adminpass124", ptr(javaAdminHash)) {
		t.Fatal("a wrong password was accepted")
	}
	// Java's split drops trailing empty parts, so a trailing $ is still accepted there
	if !VerifyPassword("adminpass123", ptr(javaAdminHash+"$")) {
		t.Fatal("trailing $ not accepted")
	}
}

func TestHashFormatAndRoundTrip(t *testing.T) {
	h := HashPassword("pässwörd 😀")
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected format %q", h)
	}
	parts := strings.Split(h, "$")
	if len(parts) != 6 || len(parts[4]) != 22 || len(parts[5]) != 43 || strings.Count(h, "=") != 4 {
		t.Fatalf("unexpected encoding %q", h)
	}
	if !VerifyPassword("pässwörd 😀", &h) || VerifyPassword("pässwörd", &h) {
		t.Fatal("round trip failed")
	}
	if HashPassword("x") == HashPassword("x") {
		t.Fatal("salt not random")
	}
}

func TestVerifyRejectsBadHashes(t *testing.T) {
	salt, hash := "Se3seHksvUFuyXfcoYIxcQ", "D5i1ARh5DMkDsvGIbMZ3vJUek1iU9OUiyiS00YJh3ys"
	bad := []string{
		"",
		"plain",
		"$argon2i$v=19$m=19456,t=2,p=1$" + salt + "$" + hash,
		"$argon2id$v=16$m=19456,t=2,p=1$" + salt + "$" + hash,
		"$argon2id$v=19$m=4,t=2,p=1$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=0,p=1$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=21,p=1$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=2,p=17$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=2,p=1,x=1$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=2$" + salt + "$" + hash,
		"$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$",
		"$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$AAA",
		"$argon2id$v=19$m=19456,t=2,p=1$!!$" + hash,
	}
	for _, b := range bad {
		if VerifyPassword("adminpass123", &b) {
			t.Errorf("accepted %q", b)
		}
	}
	if VerifyPassword("adminpass123", nil) {
		t.Error("nil hash accepted")
	}
}

func TestUsernameRules(t *testing.T) {
	cases := map[string]bool{
		"abc": true, "a.b": true, "a_b-c": true, "0ab": true, strings.Repeat("a", 32): true,
		"ab": false, strings.Repeat("a", 33): false, ".ab": false, "-ab": false, "Abc": false, "a b": false,
		"äbc": false, "": false,
	}
	for name, want := range cases {
		if got := IsValidUsername(name); got != want {
			t.Errorf("IsValidUsername(%q) = %v, want %v", name, got, want)
		}
	}
	norm := map[string]string{
		"  Alice\t":   "alice",
		"\x00BOB\x1f": "bob",
		"\u00a0bob":   "\u00a0bob", // Java's trim only removes characters up to U+0020
		"İxx":         "i\u0307xx", // full case mapping, like Java's toLowerCase(Locale.ROOT)
	}
	for in, want := range norm {
		if got := NormalizeUsername(in); got != want {
			t.Errorf("NormalizeUsername(%q) = %q, want %q", in, got, want)
		}
	}
	if IsValidUsername(NormalizeUsername("İxx")) {
		t.Error("İxx must stay invalid, as in Java")
	}
}

func TestEmailRules(t *testing.T) {
	cases := map[string]bool{
		"a@b.co": true, "first.last+tag@sub.example.org": true, "ü@example.com": true,
		"a@b": false, "a b@c.de": false, "a\x0b@c.de": false, "a@-b.de": false, "a@b-.de": false,
		"a@b..de": false, "a\"b@c.de": false, "@c.de": false, strings.Repeat("a", 65) + "@c.de": false,
		strings.Repeat("a", 64) + "@c.de": true,
		// Checked against the Java pattern
		"a@" + strings.Repeat("b", 63) + ".de":  true,
		"a@" + strings.Repeat("b", 64) + ".de":  false,
		"a@" + strings.Repeat("b", 62) + "x.de": true,
		strings.Repeat("😀", 64) + "@c.de":       true,
		strings.Repeat("😀", 65) + "@c.de":       false,
		"a\u00a0b@c.de":                         true, "a\u2003b@c.de": true,
		"a@b.de\n": false,
	}
	for email, want := range cases {
		if got := IsValidEmail(email); got != want {
			t.Errorf("IsValidEmail(%q) = %v, want %v", email, got, want)
		}
	}
	long := strings.Repeat("a", 60) + "@" + strings.Repeat(strings.Repeat("b", 60)+".", 3) + "cde" // 247 chars
	if !IsValidEmail(long) {
		t.Errorf("%d-character address refused", len(long))
	}
	if IsValidEmail(long + strings.Repeat("f", 8)) { // 255
		t.Error("255-character address accepted")
	}
}

func TestPasswordRules(t *testing.T) {
	if ValidateNewPassword("") != "Enter a password" {
		t.Error("empty")
	}
	if ValidateNewPassword(strings.Repeat("x", 256)) != "" {
		t.Error("256 refused")
	}
	if ValidateNewPassword(strings.Repeat("x", 257)) != "Password must be at most 256 characters" {
		t.Error("257 accepted")
	}
	// UTF-16 code units, as Java counts: an emoji is 2
	if ValidateNewPassword(strings.Repeat("😀", 128)) != "" {
		t.Error("128 emoji refused")
	}
	if ValidateNewPassword(strings.Repeat("😀", 128)+"x") == "" {
		t.Error("257 code units accepted")
	}
	if ValidateNewPassword(strings.Repeat("é", 256)) != "" {
		t.Error("256 é refused")
	}
}

func TestResetCodeHelpers(t *testing.T) {
	if got := normalizeCode(" abcd-ef23\t"); got != "ABCDEF23" {
		t.Errorf("normalizeCode = %q", got)
	}
	// SHA-256 of "ABCDEF23"
	if got := hashCode("ABCDEF23"); got != "9185f3c8b6f26feaca3f87f609b284323121a6771893bf9119058fe101d64749" {
		t.Errorf("hashCode = %q", got)
	}
	if hashCode("é") != hashCode("?") || hashCode("😀") != hashCode("?") {
		t.Error("non-ASCII characters must hash as '?', like Java's US-ASCII encoder")
	}
	code := randomFrom(codeAlphabet, 8)
	if len(code) != 8 || strings.Trim(code, codeAlphabet) != "" {
		t.Errorf("bad code %q", code)
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(3, time.Minute)
	l.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		l.RecordFailure("k")
	}
	if l.IsBlocked("k") {
		t.Fatal("blocked after 2 of 3")
	}
	l.RecordFailure("k")
	if !l.IsBlocked("k") || l.IsBlocked("other") {
		t.Fatal("not blocked after 3")
	}
	now = now.Add(61 * time.Second)
	if l.IsBlocked("k") {
		t.Fatal("still blocked after the window")
	}
	l.RecordFailure("k")
	l.RecordFailure("k")
	l.RecordFailure("k")
	l.Reset("k")
	if l.IsBlocked("k") {
		t.Fatal("blocked after reset")
	}
}

func TestReadLine(t *testing.T) {
	cases := []struct {
		in   string
		line string
		ok   bool
	}{
		{"pw\n", "pw", true}, {"pw\r\nmore", "pw", true}, {"pw\rmore", "pw", true}, {"pw", "pw", true},
		{"\n", "", true}, {"", "", false},
	}
	for _, c := range cases {
		line, ok := readLine(strings.NewReader(c.in))
		if line != c.line || ok != c.ok {
			t.Errorf("readLine(%q) = %q, %v", c.in, line, ok)
		}
	}
}
