package auth

// Sign-in limits per username and client address, and password reset code checks that run one at a time.

import (
	"encoding/json"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// loginVia signs in from a connection address, with an X-Forwarded-For header when xff isn't empty.
func (e *testEnv) loginVia(remote, xff, username, password string) hresp {
	e.t.Helper()
	req := httptest.NewRequest("POST", "/api/v2/auth/local/login",
		strings.NewReader(js(map[string]any{"username": username, "password": password})))
	req.RemoteAddr = net.JoinHostPort(remote, "40000")
	req.Header.Set("Content-Type", "application/json")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	e.a.Router.ServeHTTP(rec, req)
	r := hresp{Status: rec.Code, Body: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &r.JSON)
	return r
}

func TestLoginLimitPerUsernameAndAddress(t *testing.T) {
	const (
		tooMany  = "Too many failed sign-in attempts. Try again in 15 minutes."
		invalid  = "Invalid username or password"
		proxy    = "10.0.0.1"
		password = "alice-password-1"
	)
	type try struct {
		remote, xff, username, password string
		times                           int // repeat count; 0 means once
		status                          int // checked on the last try only; 0 means not checked
		message                         string
	}
	cases := []struct {
		name     string
		settings map[string]string
		tries    []try
	}{
		{
			name: "wrong passwords lock the account only for the address they came from",
			tries: []try{
				{remote: "198.51.100.1", username: "alice", password: "wrong", times: 10, status: 401, message: invalid},
				{remote: "198.51.100.1", username: "alice", password: password, status: 429, message: tooMany},
				{remote: "198.51.100.2", username: "alice", password: password, status: 200},
			},
		},
		{
			name: "nine wrong passwords leave the account open at that address",
			tries: []try{
				{remote: "198.51.100.1", username: "alice", password: "wrong", times: 9, status: 401},
				{remote: "198.51.100.1", username: "alice", password: password, status: 200},
			},
		},
		{
			name: "the username is normalized before it is counted",
			tries: []try{
				{remote: "198.51.100.1", username: " ALICE ", password: "wrong", times: 10, status: 401},
				{remote: "198.51.100.1", username: "alice", password: password, status: 429, message: tooMany},
			},
		},
		{
			name: "the per-address limit of 20 still applies across usernames",
			tries: []try{
				{remote: "198.51.100.3", username: "ghost", password: "x", times: 9},
				{remote: "198.51.100.3", username: "phantom", password: "x", times: 9},
				{remote: "198.51.100.3", username: "spectre", password: "x", times: 2, status: 401},
				{remote: "198.51.100.3", username: "alice", password: password, status: 429, message: tooMany},
				{remote: "198.51.100.4", username: "alice", password: password, status: 200},
			},
		},
		{
			name: "X-Forwarded-For from an untrusted connection doesn't give a fresh count",
			tries: []try{
				{remote: "198.51.100.5", username: "alice", password: "wrong", times: 10},
				{remote: "198.51.100.5", xff: "203.0.113.50", username: "alice", password: password, status: 429, message: tooMany},
			},
		},
		{
			name:     "behind a trusted proxy each client address counts on its own",
			settings: map[string]string{"pastefy.trustedproxies": proxy},
			tries: []try{
				{remote: proxy, xff: "203.0.113.1", username: "alice", password: "wrong", times: 10, status: 401},
				{remote: proxy, xff: "203.0.113.1", username: "alice", password: password, status: 429, message: tooMany},
				{remote: proxy, xff: "203.0.113.2", username: "alice", password: password, status: 200},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.settings)
			e.user("alice", password, store.UserTypeUser)
			for i, tr := range tc.tries {
				n := tr.times
				if n == 0 {
					n = 1
				}
				var r hresp
				for j := 0; j < n; j++ {
					r = e.loginVia(tr.remote, tr.xff, tr.username, tr.password)
				}
				if tr.status != 0 {
					expectResp(t, tc.name+": try "+strconv.Itoa(i), r, tr.status, tr.message)
				}
			}
		})
	}
}

// The limiter keys hold the username and the address, so the lockout one address causes is separate from another's.
func TestLoginLimitKeys(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-password-1", store.UserTypeUser)
	e.loginVia("198.51.100.9", "", "Alice", "wrong")
	e.loginVia("2001:db8::1", "", "alice", "wrong")
	e.local.UserLimiter.mu.Lock()
	defer e.local.UserLimiter.mu.Unlock()
	for _, k := range []string{"user:alice@198.51.100.9", "user:alice@2001:db8::1"} {
		if len(e.local.UserLimiter.failures[k]) != 1 {
			t.Errorf("key %q: %d failures, want 1 (keys %v)", k, len(e.local.UserLimiter.failures[k]), e.local.UserLimiter.failures)
		}
	}
	if _, ok := e.local.UserLimiter.failures["user:alice"]; ok {
		t.Error("failure counted under the username alone")
	}
}

// A password reset ends the lockout for the address that reset it, not for others.
func TestResetClearsLimitForThatAddress(t *testing.T) {
	e := newMailEnv(t, nil)
	e.user("alice", "old-password-1", store.UserTypeUser)
	for _, ip := range []string{defaultIP, "198.51.100.20"} {
		for i := 0; i < 10; i++ {
			e.local.UserLimiter.RecordFailure(userKey("alice", ip))
		}
	}
	expectResp(t, "request", e.post(resetRequest, "", js(map[string]any{"email": "alice@example.com"})), 200, "")
	_, code := e.codeFromMail(0)
	r := e.post(resetConfirm, "", js(map[string]any{"email": "alice@example.com", "code": code, "new_password": "new-password-1"}))
	expectResp(t, "confirm", r, 200, "")
	if e.local.UserLimiter.IsBlocked(userKey("alice", defaultIP)) {
		t.Error("the resetting address is still locked out")
	}
	if !e.local.UserLimiter.IsBlocked(userKey("alice", "198.51.100.20")) {
		t.Error("another address's lockout was cleared")
	}
}

// Reset code checks run one at a time: parallel wrong guesses can't get past the 5-guess limit, and a right code
// can't be used twice.
func TestResetCodeConcurrentChecks(t *testing.T) {
	cases := []struct {
		name        string
		wrong       int  // parallel wrong guesses
		right       int  // parallel right guesses
		consume     bool // whether right guesses use the code up
		wantOK      int  // how many right guesses pass
		rightAfter  bool // whether the right code still works afterwards
		wantAttempt int  // attempts stored afterwards, when the code is left
	}{
		{name: "20 parallel wrong guesses delete the code", wrong: 20, rightAfter: false},
		{name: "4 parallel wrong guesses are all counted", wrong: 4, rightAfter: true, wantAttempt: 4},
		{name: "a right code is used once", right: 10, consume: true, wantOK: 1, rightAfter: false},
		{name: "a right code checked without using it up keeps working", right: 10, wantOK: 10, rightAfter: true},
		{name: "wrong and right guesses together", wrong: 6, right: 6, consume: true, wantOK: -1, rightAfter: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			u := testapp.User(t, e.a, "alice001", "alice")
			code, err := e.local.IssueResetCode(u)
			if err != nil {
				t.Fatal(err)
			}
			var ok atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := 0; i < tc.wrong+tc.right; i++ {
				guess := code
				if i < tc.wrong {
					guess = "ZZZZ-ZZZZ"
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if e.local.CheckResetCode(u, &guess, tc.consume) {
						ok.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()
			got := int(ok.Load())
			switch {
			case tc.wantOK >= 0 && got != tc.wantOK:
				t.Errorf("%d right guesses passed, want %d", got, tc.wantOK)
			case tc.wantOK < 0 && got > 1:
				t.Errorf("%d right guesses passed, want at most 1", got)
			}
			if tc.rightAfter && tc.wantAttempt > 0 {
				rows := e.resetCodeRows(u)
				if len(rows) != 1 || store.Deref(rows[0].Attempts) != tc.wantAttempt {
					t.Errorf("stored code %v, want one with %d attempts", rows, tc.wantAttempt)
				}
			}
			if after := e.local.CheckResetCode(u, &code, false); after != tc.rightAfter {
				t.Errorf("right code afterwards: %v, want %v", after, tc.rightAfter)
			}
		})
	}
}
