package oauth

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/oauth/mockidp"
)

const codeExpired = `{"success":false,"exception":"HTTPException","message":"This sign-in link has expired or was already used. Please sign in again.","error":true,"exists":false}`

func TestSignInCodeStore(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newSignInCodes()
	s.now = func() time.Time { return now }

	a := s.issue("key-a")
	if len(a) != 43 || strings.ContainsAny(a, "+/=") {
		t.Errorf("code %q isn't 32 random bytes in base64url", a)
	}
	b := s.issue("key-b")
	if a == b {
		t.Fatal("two codes are the same")
	}

	cases := []struct {
		name    string
		code    string
		advance time.Duration
		wantKey string
		wantOK  bool
	}{
		{"unknown code", "nope", 0, "", false},
		{"empty code", "", 0, "", false},
		{"right code", a, 0, "key-a", true},
		{"used code", a, 0, "", false},
		{"code at 60 seconds has expired", b, 60 * time.Second, "", false},
		{"expired code stays unusable", b, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now = now.Add(tc.advance)
			key, ok := s.redeem(tc.code)
			if key != tc.wantKey || ok != tc.wantOK {
				t.Errorf("redeem = %q, %v; want %q, %v", key, ok, tc.wantKey, tc.wantOK)
			}
		})
	}

	// Just inside the 60 seconds it still works
	c := s.issue("key-c")
	now = now.Add(59 * time.Second)
	if key, ok := s.redeem(c); !ok || key != "key-c" {
		t.Errorf("code at 59 seconds: %q %v", key, ok)
	}

	// Expired codes are dropped when a new one is issued
	s.issue("key-d")
	now = now.Add(time.Minute)
	s.issue("key-e")
	if n := s.len(); n != 1 {
		t.Errorf("%d codes kept, want 1", n)
	}
}

func TestSignInCodeStoreIsBounded(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := newSignInCodes()
	s.max = 3
	s.now = func() time.Time { return now }
	var codes []string
	for i := 0; i < 5; i++ {
		codes = append(codes, s.issue("key-"+string(rune('a'+i))))
		now = now.Add(time.Second)
	}
	if n := s.len(); n != 3 {
		t.Errorf("%d codes kept, want 3", n)
	}
	for i, c := range codes {
		_, ok := s.redeem(c)
		if want := i >= 2; ok != want {
			t.Errorf("code %d usable: %v, want %v (the oldest are dropped first)", i, ok, want)
		}
	}
	if newSignInCodes().max != maxSignInCodes || maxSignInCodes != 10_000 {
		t.Error("default bound changed")
	}
}

func TestExchangeEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	post := func(contentType, body string) response {
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+PassportPrefix+"/exchange", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		return e.do(req)
	}

	// A real sign-in's code
	r := e.oidcLogin("google", "x-1", "Exchange Test", "x@example.com", "")
	code := codeFrom(t, r)
	x := post("application/json", `{"code":"`+code+`"}`)
	var got map[string]any
	if err := json.Unmarshal([]byte(x.body), &got); err != nil || x.status != 200 {
		t.Fatalf("exchange: %d %s", x.status, x.body)
	}
	key, _ := got["key"].(string)
	if got["success"] != true || len(got) != 2 || !strings.HasPrefix(x.body, `{"success":true,"key":"`) {
		t.Errorf("exchange body %s", x.body)
	}
	if x.header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control %q", x.header.Get("Cache-Control"))
	}
	if w := e.whoami(key); w["logged_in"] != true || w["name"] != "Exchange Test" {
		t.Errorf("exchanged key doesn't sign in: %v", w)
	}

	// The code from a plain provider works the same way
	pc := codeFrom(t, e.plainLogin("discord", mockidp.EncodeCode("4711", "Plain", "p@example.com")))
	formCode := codeFrom(t, e.plainLogin("github", mockidp.EncodeCode("4712", "Form", "f@example.com")))

	cases := []struct {
		name        string
		contentType string
		body        string
		status      int
		want        string // exact body, or "" to check the key only
	}{
		{"plain provider code", "application/json", `{"code":"` + pc + `"}`, 200, ""},
		{"form-encoded body", "application/x-www-form-urlencoded", "code=" + formCode, 200, ""},
		{"code used again", "application/json", `{"code":"` + code + `"}`, 400, codeExpired},
		{"unknown code", "application/json", `{"code":"not-a-code"}`, 400, codeExpired},
		{"session key instead of a code", "application/json", `{"code":"` + key + `"}`, 400, codeExpired},
		{"empty code", "application/json", `{"code":""}`, 400, codeExpired},
		{"null code", "application/json", `{"code":null}`, 400, codeExpired},
		{"number code", "application/json", `{"code":12345}`, 400, codeExpired},
		{"object code", "application/json", `{"code":{"a":1}}`, 400, codeExpired},
		{"no code", "application/json", `{}`, 400, codeExpired},
		{"empty body", "", ``, 400, codeExpired},
		{"null body", "application/json", `null`, 400, codeExpired},
		{"broken JSON", "application/json", `{"code":`, 400, ""},
		{"JSON array", "application/json", `[]`, 400, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := post(tc.contentType, tc.body)
			if r.status != tc.status {
				t.Fatalf("status %d, want %d (%s)", r.status, tc.status, r.body)
			}
			if tc.want != "" && r.body != tc.want {
				t.Errorf("body %s, want %s", r.body, tc.want)
			}
			if tc.status == 200 {
				var out struct{ Key string }
				json.Unmarshal([]byte(r.body), &out)
				if w := e.whoami(out.Key); w["logged_in"] != true {
					t.Errorf("key doesn't sign in: %v", w)
				}
			} else if r.header.Get("Cache-Control") == "no-store" || strings.Contains(r.body, `"key"`) {
				t.Errorf("refusal looks like a success: %v %s", r.header, r.body)
			}
		})
	}

	// A code left for 60 seconds no longer works
	late := codeFrom(t, e.oidcLogin("google", "x-2", "Late", "l@example.com", ""))
	e.s.codes.mu.Lock()
	e.s.codes.now = func() time.Time { return time.Now().Add(61 * time.Second) }
	e.s.codes.mu.Unlock()
	if r := post("application/json", `{"code":"`+late+`"}`); r.status != 400 || r.body != codeExpired {
		t.Errorf("expired code: %d %s", r.status, r.body)
	}
}

// The redirect keeps remember=1 next to the code, as the Java server does.
func TestCallbackRedirectKeepsRemember(t *testing.T) {
	e := newEnv(t, nil)
	cases := []struct {
		name     string
		remember bool
	}{{"remembered", true}, {"not remembered", false}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cookies []string
			if tc.remember {
				cookies = append(cookies, RememberCookie+"=1")
			}
			r := e.plainLogin("twitch", mockidp.EncodeCode("888", "twitchy", "tw@example.com"), cookies...)
			loc := r.header.Get("Location")
			if got := strings.HasSuffix(loc, "&remember=1"); got != tc.remember {
				t.Errorf("location %q", loc)
			}
			k := e.a.Store.AuthKeyByKey(e.keyFrom(r))
			if k == nil || k.Remember == nil || *k.Remember != tc.remember {
				t.Errorf("key %+v", k)
			}
		})
	}
}
