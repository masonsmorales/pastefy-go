package config

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestInt(t *testing.T) {
	c := New()
	c.Set("a", "42")
	c.Set("b", " 7 ")
	c.Set("c", "seven")
	c.Set("d", "-3")
	c.Set("e", "")
	tests := []struct {
		key  string
		def  int
		want int
	}{
		{"a", 1, 42},
		{"A", 1, 42},
		{"b", 1, 7},
		{"c", 5, 5},
		{"d", 1, -3},
		{"e", 9, 9},
		{"missing", 11, 11},
	}
	for _, tt := range tests {
		if got := c.Int(tt.key, tt.def); got != tt.want {
			t.Errorf("Int(%q, %d) = %d, want %d", tt.key, tt.def, got, tt.want)
		}
	}
}

func TestBoolGetLookupHasUnset(t *testing.T) {
	c := New()
	c.Set("Flag.One", " TRUE ")
	c.Set("flag.two", "yes")
	c.Set("empty", "")
	if !c.Bool("flag.one", false) || c.Bool("flag.two", true) || !c.Bool("missing", true) || c.Bool("missing", false) {
		t.Error("Bool")
	}
	if c.Get("FLAG.ONE", "d") != " TRUE " || c.Get("missing", "d") != "d" || c.Get("empty", "d") != "" {
		t.Error("Get")
	}
	if v, ok := c.Lookup("empty"); !ok || v != "" {
		t.Error("Lookup of an empty value")
	}
	if _, ok := c.Lookup("missing"); ok {
		t.Error("Lookup of a missing key")
	}
	if !c.Has("empty") || c.Has("missing") {
		t.Error("Has")
	}
	c.Unset("FLAG.one")
	if c.Has("flag.one") {
		t.Error("Unset")
	}
}

func TestKeysAndPrefix(t *testing.T) {
	c := New()
	for k, v := range map[string]string{
		"database.customparams.sslmode": "require",
		"Database.CustomParams.Timeout": "5",
		"database.customparamsx":        "not under the prefix",
		"database.customparams":         "the prefix itself",
		"server.name":                   "http://x",
	} {
		c.Set(k, v)
	}
	wantKeys := []string{"database.customparams", "database.customparams.sslmode", "database.customparams.timeout", "database.customparamsx", "server.name"}
	if got := c.Keys(); !reflect.DeepEqual(got, wantKeys) {
		t.Errorf("Keys() = %v, want %v", got, wantKeys)
	}
	if got, want := c.Prefix("DATABASE.customparams"), map[string]string{"sslmode": "require", "timeout": "5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Prefix = %v, want %v", got, want)
	}
	if got := c.Prefix("nothing"); len(got) != 0 {
		t.Errorf("Prefix(nothing) = %v", got)
	}
	if got := New().Keys(); len(got) != 0 {
		t.Errorf("empty Keys() = %v", got)
	}
}

func TestServerName(t *testing.T) {
	c := New()
	if got := c.ServerName(); got != "http://localhost" {
		t.Errorf("default %q", got)
	}
	c.Set("server.name", "https://paste.example.com")
	if got := c.ServerName(); got != "https://paste.example.com" {
		t.Errorf("set %q", got)
	}
	// SERVER_NAME without a scheme is refused at load time, so the default applies
	c = Load("", []string{"SERVER_NAME=paste.example.com"}, func(string) {})
	if got := c.ServerName(); got != "http://localhost" {
		t.Errorf("invalid %q", got)
	}
}

func TestLoadEdgeCases(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.env")
	writeFile(t, bad, "DATABASE_NAME=fromfile\nBROKEN=\"open\n")
	var logs []string
	c := Load(bad, []string{"=novalue", "NOEQUALS", "http.server.port=1", "DATABASE_USER=u=v", "SERVER_NAME=https://ok.example"}, func(m string) { logs = append(logs, m) })
	if len(logs) != 1 || logs[0] != "CONFIG ERROR: bad.env line 2 (BROKEN) has an unclosed quote or text after the closing quote. Skipping it." {
		t.Errorf("logs %v", logs)
	}
	if c.Get("database.name", "") != "fromfile" {
		t.Error("the readable lines of a .env file with a bad line should still apply")
	}
	if c.Get("database.user", "") != "u=v" {
		t.Errorf("value with '=' %q", c.Get("database.user", ""))
	}
	if c.Has("http.server.port") {
		t.Error("an already dotted lower-case name should be ignored")
	}
	if len(c.Keys()) != 3 {
		t.Errorf("keys %v", c.Keys())
	}
	// A .env path that can't be read (here a folder) is logged without its contents and skipped
	logs = nil
	if c := Load(dir, []string{"DATABASE_NAME=x"}, func(m string) { logs = append(logs, m) }); c.Get("database.name", "") != "x" {
		t.Error("environment should still apply when .env can't be read")
	}
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "CONFIG ERROR: "+filepath.Base(dir)+" couldn't be read (") || !strings.HasSuffix(logs[0], "). Its settings aren't used.") {
		t.Errorf("unreadable .env logs %v", logs)
	}
	if got := ioErrorKind(errors.New("plain")); got != "plain" {
		t.Errorf("ioErrorKind %q", got)
	}
	// A broken file with no logger and a missing file are both fine
	Load(bad, nil, nil)
	if c := Load(filepath.Join(dir, "missing.env"), []string{"DATABASE_NAME=x"}, nil); c.Get("database.name", "") != "x" {
		t.Error("missing .env file")
	}
}

func TestParseEnvFileBranches(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want map[string]string
		logs []string
	}{
		{"plain", "A=1", map[string]string{"A": "1"}, nil},
		{"export prefix", "export A=1", map[string]string{"A": "1"}, nil},
		{"spaces around =", "  A  =  v  ", map[string]string{"A": "v"}, nil},
		{"dotted key", "pastefy.dev=true", map[string]string{"pastefy.dev": "true"}, nil},
		{"byte order mark", "\uFEFFA=1", map[string]string{"A": "1"}, nil},
		{"empty value", "A=", map[string]string{"A": ""}, nil},
		{"comment line", "# A=1", map[string]string{}, nil},
		{"unquoted comment after space", "A=x # c", map[string]string{"A": "x"}, nil},
		{"unquoted comment after tab", "A=x\t# c", map[string]string{"A": "x"}, nil},
		{"unquoted # without space is kept", "A=x#y", map[string]string{"A": "x#y"}, nil},
		{"value starting with #", "A=#x", map[string]string{"A": "#x"}, nil},
		{"double quotes removed", `A="x"`, map[string]string{"A": "x"}, nil},
		{"single quotes literal", `A='a\n"b'`, map[string]string{"A": `a\n"b`}, nil},
		{"escapes in double quotes", `A="a\nb\tc\"d\\e\qf"`, map[string]string{"A": "a\nb\tc\"d\\e\\qf"}, nil},
		{"comment right after closing quote", `A="x"# c`, map[string]string{"A": "x"}, nil},
		{"space and comment after closing quote", `A="x" # c`, map[string]string{"A": "x"}, nil},
		{"tab and comment after closing quote", "A=\"x\"\t# c", map[string]string{"A": "x"}, nil},
		{"quoted # kept, comment after", `A="a # b"   # c`, map[string]string{"A": "a # b"}, nil},
		{"spaces kept inside quotes", `A="  x  "`, map[string]string{"A": "  x  "}, nil},
		{"spaces before quoted value", `A=   "v"`, map[string]string{"A": "v"}, nil},
		{"text after closing quote", `A="x" y`, map[string]string{},
			[]string{"CONFIG ERROR: .env line 1 (A) has an unclosed quote or text after the closing quote. Skipping it."}},
		{"unclosed quote", "A=\"secret", map[string]string{},
			[]string{"CONFIG ERROR: .env line 1 (A) has an unclosed quote or text after the closing quote. Skipping it."}},
		{"trailing backslash in quotes", `A="abc\`, map[string]string{},
			[]string{"CONFIG ERROR: .env line 1 (A) has an unclosed quote or text after the closing quote. Skipping it."}},
		{"no =", "LONELY", map[string]string{}, []string{"CONFIG ERROR: .env line 1 isn't KEY=value. Skipping it."}},
		{"empty key", "=1", map[string]string{}, []string{"CONFIG ERROR: .env line 1 isn't KEY=value. Skipping it."}},
		{"bad key", "MY-KEY=1", map[string]string{}, []string{"CONFIG ERROR: .env line 1 isn't KEY=value. Skipping it."}},
		{"quoted key", `"Q"=1`, map[string]string{}, []string{"CONFIG ERROR: .env line 1 isn't KEY=value. Skipping it."}},
		{"bad line skipped, others kept", "A=1\n\nB=\"open\nC=3", map[string]string{"A": "1", "C": "3"},
			[]string{"CONFIG ERROR: .env line 3 (B) has an unclosed quote or text after the closing quote. Skipping it."}},
		{"CRLF line endings", "A=1\r\nB=\"2\"\r\n", map[string]string{"A": "1", "B": "2"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs []string
			got := ParseEnvFile(tt.src, ".env", func(m string) { logs = append(logs, m) })
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if !reflect.DeepEqual(logs, tt.logs) {
				t.Errorf("logs %q, want %q", logs, tt.logs)
			}
			for _, l := range logs {
				if strings.Contains(l, "secret") || strings.Contains(l, "open") {
					t.Errorf("a value leaked into the log: %q", l)
				}
			}
		})
	}
	// No logger is fine
	if got := ParseEnvFile("BAD", ".env", nil); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestIsHTTPURLAndUnquote(t *testing.T) {
	urls := map[string]bool{
		"https://example.com":      true,
		"HTTP://example.com:8080/": true,
		"ftp://example.com":        false,
		"https://":                 false,
		"example.com":              false,
		"http://[::1":              false,
		"://bad":                   false,
	}
	for in, want := range urls {
		if got := IsHTTPURL(in); got != want {
			t.Errorf("IsHTTPURL(%q) = %v, want %v", in, got, want)
		}
	}
	quotes := map[string]string{`"a"`: "a", `'a'`: "a", `"a'`: `"a'`, `"`: `"`, `""`: "", "plain": "plain"}
	for in, want := range quotes {
		if got := Unquote(in); got != want {
			t.Errorf("Unquote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrintable(t *testing.T) {
	if got := printable("a\nb\t\"c\""); got != `a?b?\"c\"` {
		t.Errorf("control characters and quotes: %q", got)
	}
	long := strings.Repeat("é", 150)
	if got := printable(long); got != strings.Repeat("é", 100)+"..." {
		t.Errorf("long value: %d runes", len([]rune(got)))
	}
	// A refused value is logged through printable
	_, log := run("http.server.port", "8\n0")
	if len(log) != 1 || !strings.Contains(log[0], `HTTP_SERVER_PORT="8?0"`) {
		t.Errorf("log %v", log)
	}
}

func TestParseSizeAndHumanSizeEdges(t *testing.T) {
	sizes := map[string]int64{
		"1t":                    1 << 40,
		" 2 MiB ":               2 << 20,
		"3b":                    3,
		"99999999999999999999":  -1, // doesn't fit in int64
		"9999999999999999999tb": -1,
		"16777216TB":            -1, // overflows when shifted
		"8388607TB":             8388607 << 40,
		"1pb":                   -1,
	}
	for in, want := range sizes {
		if got := ParseSize(in); got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", in, got, want)
		}
	}
	human := map[int64]string{
		0:          "0 bytes",
		1023:       "1023 bytes",
		1024:       "1 KB",
		1 << 30:    "1 GB",
		3 << 39:    "1.5 TB",
		5000 << 40: "5000 TB",
		1536 << 20: "1.5 GB",
	}
	for in, want := range human {
		if got := HumanSize(in); got != want {
			t.Errorf("HumanSize(%d) = %q, want %q", in, got, want)
		}
	}
}
