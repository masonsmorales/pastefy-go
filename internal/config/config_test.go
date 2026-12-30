package config

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// run validates one setting and returns the config and the logged messages (a port of the Java ConfigValidatorSelfTest).
func run(kv ...string) (*Config, []string) {
	c := New()
	for i := 0; i < len(kv); i += 2 {
		c.Set(kv[i], kv[i+1])
	}
	var log []string
	Validate(c, func(m string) { log = append(log, m) })
	return c, log
}

func logged(log []string, env string) bool {
	for _, m := range log {
		if strings.Contains(m, env+"=") {
			return true
		}
	}
	return false
}

func TestValidate(t *testing.T) {
	ck := func(name string, got, want any) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	c, log := run("pastefy.tags.anonymousediting", "foo")
	ck("boolean 'foo' logged", logged(log, "PASTEFY_ANONYMOUS_TAG_EDITING"), true)
	ck("boolean 'foo' falls back to false", c.Get("pastefy.tags.anonymousediting", ""), "false")
	ck("message names expected values and default", strings.Contains(log[0], "expected true or false") && strings.Contains(log[0], "default instead: false"), true)
	ck("message wording", log[0], `CONFIG ERROR: PASTEFY_ANONYMOUS_TAG_EDITING="foo" isn't valid (expected true or false). Using the default instead: false.`)

	c, log = run("pastefy.publicpastes", "yes")
	ck("'yes' refused", c.Get("pastefy.publicpastes", "")+"/"+boolS(logged(log, "PASTEFY_PUBLIC_PASTES")), "true/true")
	c, log = run("pastefy.tags.anonymousediting", `"true"`)
	ck("quoted true accepted", c.Get("pastefy.tags.anonymousediting", "")+"/"+itoa(len(log)), "true/0")
	c, log = run("pastefy.tags.anonymousediting", "'TRUE' ")
	ck("single quotes, upper case, spaces", c.Get("pastefy.tags.anonymousediting", "")+"/"+itoa(len(log)), "true/0")
	c, _ = run("pastefy.loginrequired", " False")
	ck("' False' normalized", c.Get("pastefy.loginrequired", ""), "false")

	c, log = run("http.server.port", "abc")
	ck("port abc", c.Get("http.server.port", "")+"/"+boolS(logged(log, "HTTP_SERVER_PORT")), "80/true")
	c, _ = run("http.server.port", "70000")
	ck("port out of range", c.Get("http.server.port", ""), "80")
	c, log = run("http.server.port", "8080")
	ck("port 8080", c.Get("http.server.port", "")+"/"+itoa(len(log)), "8080/0")
	c, _ = run("pastefy.session.idleminutes", "0")
	ck("idle minutes 0", c.Get("pastefy.session.idleminutes", ""), "480")
	_, log = run("minio.pastesize.threshold", "-1")
	ck("threshold -1 accepted", len(log), 0)

	c, log = run("smtp.port", "smtp")
	ck("SMTP_PORT invalid -> unset", boolS(c.Has("smtp.port"))+"/"+boolS(logged(log, "SMTP_PORT")), "false/true")
	ck("computed default described", strings.Contains(log[0], "587, or 465 when SMTP_SECURITY is ssl"), true)
	c, _ = run("ratelimiter.millis", "fast")
	ck("RATELIMITER_MILLIS invalid -> unset", c.Has("ratelimiter.millis"), false)

	c, log = run("pastefy.upload.maxsize", "10 parsecs")
	ck("upload size unreadable", c.Get("pastefy.upload.maxsize", "")+"/"+boolS(logged(log, "PASTEFY_UPLOAD_MAX_SIZE")), "10MB/true")
	_, log = run("pastefy.upload.maxsize", "0")
	ck("upload size 0", len(log), 0)

	c, log = run("smtp.security", "tls")
	ck("SMTP_SECURITY tls", c.Get("smtp.security", "")+"/"+boolS(logged(log, "SMTP_SECURITY")), "starttls/true")
	c, log = run("smtp.security", "SSL")
	ck("SMTP_SECURITY SSL", c.Get("smtp.security", "")+"/"+itoa(len(log)), "ssl/0")
	c, _ = run("analytics.ipsource", "header")
	ck("ip source", c.Get("analytics.ipsource", ""), "direct")
	c, _ = run("oauth2.microsoft.tenant", "bad/tenant")
	ck("tenant with slash", c.Get("oauth2.microsoft.tenant", ""), "consumers")
	_, log = run("database.driver", "postgres")
	ck("driver logged", logged(log, "DATABASE_DRIVER"), true)

	c, log = run("server.name", "paste.example.com")
	ck("SERVER_NAME without scheme", c.Get("server.name", "")+"/"+boolS(logged(log, "SERVER_NAME")), "http://localhost/true")
	_, log = run("server.name", "https://paste.example.com")
	ck("SERVER_NAME https", len(log), 0)
	c, _ = run("elasticsearch.url", "elastic:9200")
	ck("ELASTICSEARCH_URL invalid -> unset", c.Has("elasticsearch.url"), false)

	c, log = run("pastefy.publicpastes", "")
	ck("empty counts as unset", boolS(c.Has("pastefy.publicpastes"))+"/"+itoa(len(log)), "false/0")

	c, log = run("smtp.password", `"s3cr3t-value"`, "database.name", `"quoted"`, "pastefy.dev", "nope", "oauth2.google.secret", "abc")
	ck("secrets untouched", c.Get("smtp.password", "")+"|"+c.Get("database.name", ""), `"s3cr3t-value"|"quoted"`)
	for _, m := range log {
		if strings.Contains(m, "s3cr3t") || strings.Contains(m, "abc") {
			t.Errorf("secret in message: %s", m)
		}
	}

	for _, s := range settings {
		if s.def == nil || *s.def == "" || *s.def == "none" {
			continue
		}
		if _, log := run(s.key, *s.def); len(log) > 0 {
			t.Errorf("default refused: %v", log)
		}
	}
}

func boolS(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestParseEnvFile(t *testing.T) {
	m, ok := ParseEnvFile("A=1\n  B = x # comment\nC=\"quoted # kept\"\nD='single'\n# whole comment\nE=\nF#x=1\n\nG=\"esc \\\" q\"\r\n")
	if !ok {
		t.Fatal("parse failed")
	}
	want := map[string]string{"A": "1", "  B ": "", "C": `"quoted # kept"`, "D": "'single'", "#": "", "E": "", "F": "", "G": `"esc " q"`}
	// The line is trimmed, so "  B = x" has the key "B "; the value is cut at the comment and its spaces dropped
	want["B "] = "x"
	delete(want, "  B ")
	delete(want, "#")
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%q: got %q, want %q", k, m[k], v)
		}
	}
	if _, ok := ParseEnvFile("A=\"open"); ok {
		t.Error("unclosed quote accepted")
	}
}

func TestMapVariable(t *testing.T) {
	cases := map[string]string{
		"OAUTH2_GOOGLE_CLIENT_ID":       "oauth2.google.id",
		"DATABASE_HOST":                 "database.host",
		"PASTEFY_ANONYMOUS_TAG_EDITING": "pastefy.tags.anonymousediting",
		"http.server.port":              "",
		"SERVER_NAME":                   "server.name",
	}
	for in, want := range cases {
		if got := MapVariable(in); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestLoadEnvironmentWinsOverFile(t *testing.T) {
	dir := t.TempDir()
	f := dir + "/.env"
	writeFile(t, f, "DATABASE_NAME=fromfile\nPASTEFY_PUBLIC_PASTES=\"false\"\n")
	c := Load(f, []string{"DATABASE_NAME=fromenv"}, nil)
	if c.Get("database.name", "") != "fromenv" {
		t.Errorf("environment should win, got %q", c.Get("database.name", ""))
	}
	if c.Bool("pastefy.publicpastes", true) {
		t.Error("quoted false in .env should read as false")
	}
}

func TestLoadQuotedValueWithComment(t *testing.T) {
	dir := t.TempDir()
	f := dir + "/.env"
	writeFile(t, f, "PASTEFY_ANONYMOUS_TAG_EDITING=\"true\" # let signed-out visitors edit tags\nDATABASE_NAME=pastefy # the database\n")
	var log strings.Builder
	c := Load(f, nil, func(line string) { log.WriteString(line + "\n") })
	if !c.Bool("pastefy.tags.anonymousediting", false) {
		t.Errorf("quoted true followed by a comment should read as true; log:\n%s", log.String())
	}
	if got := c.Get("database.name", ""); got != "pastefy" {
		t.Errorf("database.name = %q, the rest of the file must still be read", got)
	}
	if strings.Contains(log.String(), "CONFIG ERROR") {
		t.Errorf("unexpected CONFIG ERROR:\n%s", log.String())
	}
}

func TestParseSize(t *testing.T) {
	cases := map[string]int64{"10MB": 10 << 20, "512kb": 512 << 10, "1GiB": 1 << 30, "123": 123, "0": 0, "10 parsecs": -1, "": -1}
	for in, want := range cases {
		if got := ParseSize(in); got != want {
			t.Errorf("%q: got %d, want %d", in, got, want)
		}
	}
	if HumanSize(10<<20) != "10 MB" || HumanSize(1536) != "1.5 KB" || HumanSize(12) != "12 bytes" {
		t.Error("HumanSize")
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
