package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

func TestJavaDouble(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0.0"},
		{2, "2.0"},
		{-3, "-3.0"},
		{1.5, "1.5"},
		{-0.25, "-0.25"},
		{0.001, "0.001"},
		{9999999, "9999999.0"},
		{9999999.5, "9999999.5"},
		{1e7, "1.0E7"},
		{12345678.9, "1.23456789E7"},
		{1.234e10, "1.234E10"},
		{-2.5e12, "-2.5E12"},
		{1e-4, "1.0E-4"},
		{1.5e-7, "1.5E-7"},
	}
	for _, c := range cases {
		if got := javaDouble(c.in); got != c.want {
			t.Errorf("javaDouble(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestJSONText(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"string", "héllo", "héllo"},
		{"empty string", "", ""},
		{"number keeps its literal form", json.Number("12345"), "12345"},
		{"decimal number", json.Number("1.50"), "1.50"},
		{"true", true, "true"},
		{"false", false, "false"},
		{"null", nil, "null"},
		{"object as compact JSON", map[string]any{"b": json.Number("1"), "a": "x"}, `{"a":"x","b":1}`},
		{"array as compact JSON", []any{"a", json.Number("2"), nil}, `["a",2,null]`},
		{"plain float", 1.5, "1.5"},
	}
	for _, c := range cases {
		if got := jsonText(c.in); got != c.want {
			t.Errorf("%s: jsonText = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestGsonString(t *testing.T) {
	o, err := parseObject([]byte(`{"s":"x","n":42,"b":false,"z":null,"o":{"k":[1,2]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"s": "x", "n": "42", "b": "false", "o": `{"k":[1,2]}`} {
		if got := o.gsonString(key); got == nil || *got != want {
			t.Errorf("gsonString(%s) = %v, want %q", key, got, want)
		}
	}
	for _, key := range []string{"z", "missing"} {
		if got := o.gsonString(key); got != nil {
			t.Errorf("gsonString(%s) = %q, want nil", key, *got)
		}
	}
	if !o.has("z") || o.has("missing") {
		t.Error("has: a null value is present, a missing key isn't")
	}
	for _, bad := range []string{`[1]`, `"s"`, `{`, ``} {
		if _, err := parseObject([]byte(bad)); err == nil {
			t.Errorf("parseObject(%q) should fail", bad)
		}
	}
}

func isCoerce(err error) bool {
	var e errCoerce
	return errors.As(err, &e)
}

func TestAbstractString(t *testing.T) {
	cases := []struct {
		name    string
		in      any
		want    string // "<nil>" for a nil result
		coerced bool
	}{
		{"null", nil, "<nil>", false},
		{"string", "abc", "abc", false},
		{"true", true, "true", false},
		{"false", false, "false", false},
		{"whole number in plain form", json.Number("123456789012"), "123456789012", false},
		{"negative whole number", json.Number("-7"), "-7", false},
		{"decimal as a Java double", json.Number("2.50"), "2.5", false},
		{"whole decimal keeps .0", json.Number("3.0"), "3.0", false},
		{"exponent without a point is refused", json.Number("1e3"), "", true},
		{"number too big for a long is refused", json.Number("99999999999999999999"), "", true},
		{"object is refused", map[string]any{"a": "b"}, "", true},
		{"array is refused", []any{"a"}, "", true},
	}
	for _, c := range cases {
		got, err := abstractString(c.in, "field")
		if c.coerced {
			if !isCoerce(err) || got != nil {
				t.Errorf("%s: got %v, %v; want errCoerce", c.name, got, err)
			} else if err.Error() != "unexpected JSON value for field" {
				t.Errorf("%s: error text %q", c.name, err.Error())
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
			continue
		}
		if c.want == "<nil>" {
			if got != nil {
				t.Errorf("%s: got %q, want nil", c.name, *got)
			}
			continue
		}
		if got == nil || *got != c.want {
			t.Errorf("%s: got %v, want %q", c.name, got, c.want)
		}
	}
}

func TestOptAndReqString(t *testing.T) {
	o := jsonObject{"id": json.Number("5"), "nul": nil}
	if v, err := o.optString("missing"); v != nil || err != nil {
		t.Errorf("optString(missing) = %v, %v", v, err)
	}
	if v, err := o.reqString("missing"); v != nil || !errors.Is(err, errNPE) {
		t.Errorf("reqString(missing) = %v, %v", v, err)
	}
	if v, err := o.reqString("nul"); v != nil || err != nil {
		t.Errorf("reqString(null) = %v, %v (a present null reads as nil, as Java's string() did)", v, err)
	}
	if v, err := o.reqString("id"); err != nil || *v != "5" {
		t.Errorf("reqString(id) = %v, %v", v, err)
	}
}

func TestNumberString(t *testing.T) {
	o := jsonObject{
		"int":      json.Number("12345"),
		"neg":      json.Number("-3"),
		"dec":      json.Number("1.5"),
		"exp":      json.Number("1e3"),
		"str":      " 42 ",
		"strNeg":   "-8",
		"strBad":   "12a",
		"strDec":   "1.5",
		"true":     true,
		"false":    false,
		"null":     nil,
		"object":   map[string]any{},
		"array":    []any{json.Number("1")},
		"tooLarge": json.Number("99999999999999999999"),
	}
	cases := []struct {
		key     string
		want    string
		wantErr string // "npe" or "coerce"
	}{
		{"int", "12345", ""},
		{"neg", "-3", ""},
		{"dec", "1.5", ""},
		{"str", "42", ""},
		{"strNeg", "-8", ""},
		{"true", "1", ""},
		{"false", "0", ""},
		{"exp", "", "coerce"},
		{"tooLarge", "", "coerce"},
		{"strBad", "", "coerce"},
		{"strDec", "", "coerce"},
		{"object", "", "coerce"},
		{"array", "", "coerce"},
		{"null", "", "npe"},
		{"missing", "", "npe"},
	}
	for _, c := range cases {
		got, err := o.numberString(c.key)
		switch c.wantErr {
		case "npe":
			if !errors.Is(err, errNPE) || got != nil {
				t.Errorf("numberString(%s) = %v, %v; want errNPE", c.key, got, err)
			}
		case "coerce":
			if !isCoerce(err) || got != nil {
				t.Errorf("numberString(%s) = %v, %v; want errCoerce", c.key, got, err)
			}
		default:
			if err != nil || got == nil || *got != c.want {
				t.Errorf("numberString(%s) = %v, %v; want %q", c.key, got, err, c.want)
			}
		}
	}
}

func TestErrorMethods(t *testing.T) {
	if got := (errCoerce{"exp"}).Error(); got != "unexpected JSON value for exp" {
		t.Errorf("errCoerce: %q", got)
	}
	if got := (&OIDCError{Msg: "ID token expired"}).Error(); got != "ID token expired" {
		t.Errorf("OIDCError: %q", got)
	}
	err := oidcErr("HTTP %d from %s", 502, "idp.test")
	var oe *OIDCError
	if !errors.As(err, &oe) || err.Error() != "HTTP 502 from idp.test" {
		t.Errorf("oidcErr: %#v", err)
	}
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"https://idp.test/token":                  "idp.test",
		"https://idp.test:8443/token?x=1":         "idp.test",
		"https://user:pass@login.example.com/a/b": "login.example.com",
		"https://[::1]:443/x":                     "::1",
		"not a url":                               "",
		"://missing-scheme":                       "",
		"":                                        "",
	}
	for in, want := range cases {
		if got := hostOf(in); got != want {
			t.Errorf("hostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// userinfoServer answers GET /userinfo/{case} with a canned body and records the Authorization headers it got.
func userinfoServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/userinfo/") {
		case "same":
			io.WriteString(w, `{"sub":"user-1","email":"ui@example.com","name":"Userinfo Name","picture":"https://pic.test/1"}`)
		case "numeric-sub":
			io.WriteString(w, `{"sub":12345,"email":"num@example.com"}`)
		case "other":
			io.WriteString(w, `{"sub":"someone-else","email":"evil@example.com","name":"Evil","picture":"https://evil.test"}`)
		case "nosub":
			io.WriteString(w, `{"email":"nosub@example.com","name":"No Sub"}`)
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"sub":"user-1","email":"fail@example.com"}`)
		case "notjson":
			io.WriteString(w, `<html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), auths...)
	}
}

func TestEnrichFromUserinfo(t *testing.T) {
	srv, auths := userinfoServer(t)
	p, err := newOIDCProvider(testClient, "secret", "")
	if err != nil {
		t.Fatal(err)
	}
	p.client = srv.Client()

	type prof struct{ id, mail, name, avatar string } // "" means nil
	toProfile := func(x prof) *Profile {
		opt := func(s string) *string {
			if s == "" {
				return nil
			}
			return store.Ptr(s)
		}
		return &Profile{ID: opt(x.id), Mail: opt(x.mail), Name: opt(x.name), Avatar: opt(x.avatar)}
	}
	fromProfile := func(p *Profile) prof {
		return prof{store.Deref(p.ID), store.Deref(p.Mail), store.Deref(p.Name), store.Deref(p.Avatar)}
	}
	endpoint := func(c string) any { return srv.URL + "/userinfo/" + c }

	cases := []struct {
		name     string
		meta     jsonObject
		token    jsonObject
		in, want prof
	}{
		{"fills every missing field when the sub matches",
			jsonObject{"userinfo_endpoint": endpoint("same")}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{"user-1", "ui@example.com", "Userinfo Name", "https://pic.test/1"}},
		{"keeps what the ID token gave",
			jsonObject{"userinfo_endpoint": endpoint("same")}, jsonObject{"access_token": "at-1"},
			prof{"user-1", "", "Token Name", "https://token.pic"}, prof{"user-1", "ui@example.com", "Token Name", "https://token.pic"}},
		{"a numeric sub matches its text",
			jsonObject{"userinfo_endpoint": endpoint("numeric-sub")}, jsonObject{"access_token": "at-1"},
			prof{id: "12345"}, prof{id: "12345", mail: "num@example.com"}},
		{"another subject's userinfo is ignored",
			jsonObject{"userinfo_endpoint": endpoint("other")}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"userinfo without a sub is ignored",
			jsonObject{"userinfo_endpoint": endpoint("nosub")}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"an HTTP error leaves the profile alone",
			jsonObject{"userinfo_endpoint": endpoint("fail")}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"an answer that isn't JSON leaves the profile alone",
			jsonObject{"userinfo_endpoint": endpoint("notjson")}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"a plain-http endpoint is never called",
			jsonObject{"userinfo_endpoint": "http://idp.test/userinfo"}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"an endpoint that isn't a string is ignored",
			jsonObject{"userinfo_endpoint": map[string]any{"url": endpoint("same")}}, jsonObject{"access_token": "at-1"},
			prof{id: "user-1"}, prof{id: "user-1"}},
		{"a null access token is ignored",
			jsonObject{"userinfo_endpoint": endpoint("same")}, jsonObject{"access_token": nil},
			prof{id: "user-1"}, prof{id: "user-1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			profile := toProfile(c.in)
			p.enrichFromUserinfo(context.Background(), c.meta, c.token, profile)
			if got := fromProfile(profile); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
	for _, a := range auths() {
		if a != "Bearer at-1" {
			t.Errorf("userinfo called with Authorization %q", a)
		}
	}
	// The plain-http, non-string-endpoint and null-token cases never reached the server
	if n := len(auths()); n != 7 {
		t.Errorf("userinfo called %d times, want 7", n)
	}
}

func TestRegister(t *testing.T) {
	a := testapp.New(t, map[string]string{
		"oauth2.google.id":      "g-client",
		"oauth2.google.secret":  "g-secret",
		"oauth2.discord.id":     "dc-client",
		"oauth2.discord.secret": "dc-secret",
		"oauth2.github.id":      "NONE",
	})
	Register(a)
	if got := strings.Join(a.OAuthProviders, ","); got != "google,discord" {
		t.Fatalf("providers %q", got)
	}

	srv := httptest.NewServer(a.Router)
	t.Cleanup(srv.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(`{}`))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, string(b)
	}

	// A plain provider's start route redirects without any network call
	status, h, _ := do("GET", OAuth2Prefix+"/discord")
	want := "https://discord.com/api/oauth2/authorize?response_type=code&client_id=dc-client&prompt=consent&scope=email+identify&redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fapi%2Fv2%2Fauth%2Foauth2%2Fdiscord%2Fcallback"
	if loc := h.Get("Location"); status != 302 || !strings.HasPrefix(loc, want+"&state=") || len(loc) != len(want)+len("&state=")+43 {
		t.Errorf("discord start: %d %q", status, loc)
	}
	if c := h.Values("Set-Cookie"); len(c) == 0 || !strings.HasPrefix(c[0], StateCookiePrefix+"discord=") {
		t.Errorf("discord start cookies %q", c)
	}
	// A disabled provider has no routes
	for _, path := range []string{OAuth2Prefix + "/github", OAuth2Prefix + "/github/callback", OAuth2Prefix + "/interaapps"} {
		if status, _, body := do("GET", path); status != 404 || body != "Page not found!" {
			t.Errorf("GET %s: %d %q", path, status, body)
		}
	}
	// The InteraApps access endpoint exists, and says so when InteraApps isn't configured
	if status, _, body := do("POST", PassportPrefix+"/iaea"); status != 404 || body == "Page not found!" {
		t.Errorf("POST iaea: %d %q", status, body)
	}

	// The sign-in code exchange exists
	if status, _, body := do("POST", PassportPrefix+"/exchange"); status != 400 || !strings.Contains(body, "This sign-in link has expired") {
		t.Errorf("POST exchange: %d %q", status, body)
	}

	// The start-up lines name each provider, in order
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	flags := log.Flags()
	log.SetFlags(0)
	defer log.SetFlags(flags)
	a.RunBeforeServe()
	if got := buf.String(); got != "ADDED google as auth provider\nADDED discord as auth provider\n" {
		t.Errorf("start-up log %q", got)
	}
}
