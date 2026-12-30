package config

import (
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
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "CONFIG ERROR: "+bad+" can't be read") {
		t.Errorf("logs %v", logs)
	}
	if c.Has("database.name") {
		t.Error("a broken .env file should be ignored as a whole")
	}
	if c.Get("database.user", "") != "u=v" {
		t.Errorf("value with '=' %q", c.Get("database.user", ""))
	}
	if c.Has("http.server.port") {
		t.Error("an already dotted lower-case name should be ignored")
	}
	if len(c.Keys()) != 2 {
		t.Errorf("keys %v", c.Keys())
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
		ok   bool
		want map[string]string
	}{
		{"quoted key", `"Q"=1`, true, map[string]string{`"Q"`: "1"}},
		{"quoted key with comment", `"Q" # note`, true, map[string]string{`"Q"`: ""}},
		{"quoted key without =", `"Q" x`, false, nil},
		{"unclosed quoted key", `"Q=1`, false, nil},
		{"key without =", "LONELY", true, map[string]string{"LONELY": ""}},
		{"text after closing quote", `A="x" y`, false, nil},
		{"comment right after closing quote", `A="x"# c`, true, map[string]string{"A": `"x"`}},
		{"space and comment after closing quote", `A="x" # c`, true, map[string]string{"A": `"x"`}},
		{"tab and comment after closing quote", "A=\"x\"\t# c", true, map[string]string{"A": `"x"`}},
		{"quoted # kept, comment after", `A="a # b"   # c`, true, map[string]string{"A": `"a # b"`}},
		{"trailing spaces after closing quote", `A="x"   `, true, map[string]string{"A": `"x"`}},
		{"text then comment after closing quote", `A="x" y # c`, false, nil},
		{"escaped backslash", `A="a\\b"`, true, map[string]string{"A": `"a\b"`}},
		{"trailing backslash in quotes", `A="abc\`, false, nil},
		{"spaces before quoted value", `A=   "v"`, true, map[string]string{"A": `"v"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseEnvFile(tt.src)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v (%v)", ok, tt.ok, got)
			}
			if tt.ok && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
	if _, ok := parseQuotes(""); ok {
		t.Error("parseQuotes of empty string")
	}
	if _, ok := parseQuotes("x"); ok {
		t.Error("parseQuotes without a quote")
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
