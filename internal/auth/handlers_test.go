package auth

// In-process tests of the /api/v2/auth/local routes and sign-out, served by the app's router on a temporary SQLite
// database (see internal/integrations/testapp).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/mail"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

const defaultIP = "192.0.2.1"

type testEnv struct {
	t     *testing.T
	a     *app.App
	h     *handlers
	local *Local
	sink  *smtpSink
}

// newEnv builds the app with the local-auth routes, as Register does, keeping the handlers for inspection.
func newEnv(t *testing.T, settings map[string]string) *testEnv {
	t.Helper()
	a := testapp.New(t, settings)
	a.SetupMiddleware()
	mailer := mail.New(a.Cfg)
	a.MailEnabled = mailer.Enabled
	local := NewLocal(a)
	h := &handlers{a: a, local: local, mail: mailer}
	h.routes()
	return &testEnv{t: t, a: a, h: h, local: local}
}

// newMailEnv is newEnv with SMTP pointed at an in-process sink on 127.0.0.1, so password reset is on.
func newMailEnv(t *testing.T, settings map[string]string) *testEnv {
	t.Helper()
	sink := newSMTPSink(t)
	all := map[string]string{
		"smtp.host":     "127.0.0.1",
		"smtp.port":     fmt.Sprint(sink.port()),
		"smtp.security": "none",
		"smtp.from":     "pastefy@example.com",
	}
	for k, v := range settings {
		all[k] = v
	}
	e := newEnv(t, all)
	e.sink = sink
	return e
}

type hresp struct {
	Status int
	Body   string
	JSON   map[string]any
}

func (r hresp) str(key string) string {
	s, _ := r.JSON[key].(string)
	return s
}

// userKey is the sign-in limiter's key for a username signing in from an address.
func userKey(username, ip string) string { return "user:" + username + "@" + ip }

// post sends a JSON POST from defaultIP.
func (e *testEnv) post(path, key, body string) hresp {
	e.t.Helper()
	return e.postFrom(defaultIP, path, key, body)
}

func (e *testEnv) postFrom(ip, path, key, body string) hresp {
	e.t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.RemoteAddr = ip + ":40000"
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-Auth-Key", key)
	}
	rec := httptest.NewRecorder()
	e.a.Router.ServeHTTP(rec, req)
	r := hresp{Status: rec.Code, Body: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &r.JSON)
	return r
}

func (e *testEnv) login(user, pw string, remember bool) hresp {
	e.t.Helper()
	return e.post("/api/v2/auth/local/login", "", js(map[string]any{"username": user, "password": pw, "remember": remember}))
}

// user creates a local account with a real password hash and the email <name>@example.com.
func (e *testEnv) user(name, password, typ string) *store.User {
	e.t.Helper()
	u, err := e.local.CreateLocalUser(name, store.Ptr(name+"@example.com"), password, typ)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

// session starts a saved browser session for the user.
func (e *testEnv) session(u *store.User, remember bool) string {
	e.t.Helper()
	k, err := e.h.startSession(u, remember)
	if err != nil {
		e.t.Fatal(err)
	}
	return *k.Key
}

func (e *testEnv) apiKey(u *store.User) string {
	e.t.Helper()
	k := store.NewAuthKey(u.ID, store.AuthKeyAPI)
	if err := e.a.Store.SaveAuthKey(k); err != nil {
		e.t.Fatal(err)
	}
	return *k.Key
}

func (e *testEnv) keyExists(key string) bool { return e.a.Store.AuthKeyByKey(key) != nil }

// expectStatus checks the status and the "message" or "exception" of a response.
func expectResp(t *testing.T, name string, r hresp, status int, message string) {
	t.Helper()
	if r.Status != status {
		t.Errorf("%s: status %d, want %d (body %s)", name, r.Status, status, r.Body)
		return
	}
	if message == "" {
		return
	}
	if got := r.str("message"); got != message && r.str("exception") != message {
		t.Errorf("%s: body %s, want message or exception %q", name, r.Body, message)
	}
}

// syncBuffer is a log destination that tests can read while other goroutines log.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// captureLog sends the standard logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return buf
}

// ---- sign-in ----

func TestLogin(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-password-1", store.UserTypeUser)
	e.user("blocked", "blocked-password", store.UserTypeBlocked)
	e.user("waiting", "waiting-password", store.UserTypeAwaitingAccess)

	cases := []struct {
		name    string
		body    string
		status  int
		message string
		session bool
	}{
		{"right password", js(map[string]any{"username": "alice", "password": "alice-password-1"}), 200, "", true},
		{"username is trimmed and lower-cased", js(map[string]any{"username": "  ALICE\t", "password": "alice-password-1"}), 200, "", true},
		{"remember as a string", `{"username":"alice","password":"alice-password-1","remember":"true"}`, 200, "", true},
		{"wrong password", js(map[string]any{"username": "alice", "password": "alice-password-2"}), 401, "Invalid username or password", false},
		{"password is case-sensitive", js(map[string]any{"username": "alice", "password": "ALICE-PASSWORD-1"}), 401, "Invalid username or password", false},
		{"unknown user", js(map[string]any{"username": "nobody", "password": "alice-password-1"}), 401, "Invalid username or password", false},
		{"invalid username", js(map[string]any{"username": "a b", "password": "alice-password-1"}), 401, "Invalid username or password", false},
		{"blocked account", js(map[string]any{"username": "blocked", "password": "blocked-password"}), 403, "This account is blocked", false},
		{"blocked account, wrong password", js(map[string]any{"username": "blocked", "password": "nope"}), 401, "Invalid username or password", false},
		{"awaiting access may sign in", js(map[string]any{"username": "waiting", "password": "waiting-password"}), 200, "", true},
		{"missing password", `{"username":"alice"}`, 400, "ValidationException", false},
		{"empty username", `{"username":"","password":"x"}`, 400, "ValidationException", false},
		{"null password", `{"username":"alice","password":null}`, 400, "ValidationException", false},
		{"empty body", ``, 400, "ValidationException", false},
		{"object as password", `{"username":"alice","password":{"a":1}}`, 400, "MapperWrongTypeException", false},
		{"broken JSON", `{"username":`, 400, "", false},
		{"JSON array", `[1,2]`, 400, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := e.post("/api/v2/auth/local/login", "", tc.body)
			expectResp(t, tc.name, r, tc.status, tc.message)
			if tc.status == 200 && r.JSON["success"] != true {
				t.Errorf("success missing: %s", r.Body)
			}
			if tc.status != 200 && r.JSON["success"] != false {
				t.Errorf("success must be false: %s", r.Body)
			}
			key := r.str("key")
			if tc.session != (key != "") {
				t.Fatalf("key returned = %v, want %v (%s)", key != "", tc.session, r.Body)
			}
			if key != "" && !e.keyExists(key) {
				t.Error("returned key was not saved")
			}
		})
	}
}

func TestLoginSessionLifetime(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-password-1", store.UserTypeUser)
	cases := []struct {
		name     string
		body     string
		remember bool
		lifetime time.Duration
	}{
		{"remember me is off by default", `{"username":"alice","password":"alice-password-1"}`, false, 12 * time.Hour},
		{"remember false", `{"username":"alice","password":"alice-password-1","remember":false}`, false, 12 * time.Hour},
		{"remember true", `{"username":"alice","password":"alice-password-1","remember":true}`, true, 30 * 24 * time.Hour},
		{"remember 1", `{"username":"alice","password":"alice-password-1","remember":1}`, true, 30 * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now().Add(-time.Second)
			r := e.post("/api/v2/auth/local/login", "", tc.body)
			if r.Status != 200 {
				t.Fatalf("status %d: %s", r.Status, r.Body)
			}
			k := e.a.Store.AuthKeyByKey(r.str("key"))
			if k == nil {
				t.Fatal("key not saved")
			}
			if store.Deref(k.Type) != store.AuthKeyUser {
				t.Errorf("type %q", store.Deref(k.Type))
			}
			if store.Deref(k.Remember) != tc.remember {
				t.Errorf("remember = %v, want %v", store.Deref(k.Remember), tc.remember)
			}
			if k.ExpiresAt == nil {
				t.Fatal("no end set")
			}
			lo, hi := before.Add(tc.lifetime), time.Now().Add(tc.lifetime+time.Second)
			if k.ExpiresAt.Before(lo) || k.ExpiresAt.After(hi) {
				t.Errorf("ends at %v, want about %v from now", k.ExpiresAt, tc.lifetime)
			}
		})
	}
}

func TestLoginDisabled(t *testing.T) {
	e := newEnv(t, map[string]string{"pastefy.localauth": "false"})
	r := e.login("alice", "whatever", false)
	expectResp(t, "login with local auth off", r, 403, "FeatureDisabledException")
}

func TestLoginRateLimit(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-password-1", store.UserTypeUser)
	testapp.User(t, e.a, "bob00001", "bob")
	const tooMany = "Too many failed sign-in attempts. Try again in 15 minutes."

	t.Run("failures count per username", func(t *testing.T) {
		for i := 0; i < 9; i++ {
			e.local.UserLimiter.RecordFailure(userKey("alice", defaultIP))
		}
		// The tenth failure, a real one, reaches the limit of 10
		expectResp(t, "10th failure", e.login("alice", "wrong", false), 401, "Invalid username or password")
		expectResp(t, "right password while blocked", e.login("alice", "alice-password-1", false), 429, tooMany)
		expectResp(t, "blocked by normalized name", e.login(" Alice ", "alice-password-1", false), 429, tooMany)
		if e.local.UserLimiter.IsBlocked(userKey("bob", defaultIP)) {
			t.Error("another user was blocked")
		}
		e.local.UserLimiter.Reset(userKey("alice", defaultIP))
		expectResp(t, "after reset", e.login("alice", "alice-password-1", false), 200, "")
	})

	t.Run("success resets the username count", func(t *testing.T) {
		for i := 0; i < 9; i++ {
			e.local.UserLimiter.RecordFailure(userKey("alice", defaultIP))
		}
		expectResp(t, "sign-in", e.login("alice", "alice-password-1", false), 200, "")
		for i := 0; i < 9; i++ {
			e.local.UserLimiter.RecordFailure(userKey("alice", defaultIP))
		}
		if e.local.UserLimiter.IsBlocked(userKey("alice", defaultIP)) {
			t.Error("failures before a successful sign-in still counted")
		}
		e.local.UserLimiter.Reset(userKey("alice", defaultIP))
	})

	t.Run("failures count per client address", func(t *testing.T) {
		for i := 0; i < 20; i++ {
			e.local.IPLimiter.RecordFailure("ip:198.51.100.7")
		}
		r := e.postFrom("198.51.100.7", "/api/v2/auth/local/login", "", js(map[string]any{"username": "alice", "password": "alice-password-1"}))
		expectResp(t, "blocked address", r, 429, tooMany)
		r = e.postFrom("198.51.100.8", "/api/v2/auth/local/login", "", js(map[string]any{"username": "alice", "password": "alice-password-1"}))
		expectResp(t, "other address", r, 200, "")
	})

	t.Run("unknown usernames count too", func(t *testing.T) {
		r := e.postFrom("203.0.113.9", "/api/v2/auth/local/login", "", js(map[string]any{"username": "ghost", "password": "x"}))
		expectResp(t, "unknown user", r, 401, "")
		for i := 0; i < 9; i++ {
			e.local.UserLimiter.RecordFailure(userKey("ghost", "203.0.113.9"))
		}
		if !e.local.UserLimiter.IsBlocked(userKey("ghost", "203.0.113.9")) {
			t.Error("failure for an unknown username not counted")
		}
		for i := 0; i < 19; i++ {
			e.local.IPLimiter.RecordFailure("ip:203.0.113.9")
		}
		if !e.local.IPLimiter.IsBlocked("ip:203.0.113.9") {
			t.Error("failure not counted for the address")
		}
	})
}

// ---- sign-out and session checks ----

func TestLogout(t *testing.T) {
	e := newEnv(t, nil)
	u := testapp.User(t, e.a, "alice001", "alice")
	session := e.session(u, false)
	other := e.session(u, true)
	api := e.apiKey(u)

	expectResp(t, "signed out", e.post("/api/v2/auth/logout", "", ""), 401, "AuthenticationException")

	r := e.post("/api/v2/auth/logout", session, "")
	expectResp(t, "logout", r, 200, "")
	if r.JSON["success"] != true {
		t.Errorf("body %s", r.Body)
	}
	if e.keyExists(session) {
		t.Error("session key still exists after sign-out")
	}
	expectResp(t, "key after sign-out", e.post("/api/v2/auth/logout", session, ""), 401, "AuthenticationException")
	if !e.keyExists(other) {
		t.Error("sign-out ended another session")
	}

	// An API key can call it but isn't deleted
	expectResp(t, "logout with an API key", e.post("/api/v2/auth/logout", api, ""), 200, "")
	if !e.keyExists(api) {
		t.Error("API key deleted by sign-out")
	}
}

func TestEndedSessionsRefused(t *testing.T) {
	e := newEnv(t, nil)
	u := testapp.User(t, e.a, "alice001", "alice")
	setTimes := func(key string, remember bool, expires, lastUsed time.Time) {
		t.Helper()
		if _, err := e.a.DB.Exec("UPDATE `pastefy_auth_keys` SET `remember` = ?, `expires_at` = ?, `last_used_at` = ? WHERE `key` = ?",
			remember, expires, lastUsed, key); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	cases := []struct {
		name              string
		remember          bool
		expires, lastUsed time.Time
		want              int
	}{
		{"active session", false, now.Add(time.Hour), now.Add(-time.Hour), 200},
		{"past its end", false, now.Add(-time.Minute), now.Add(-2 * time.Minute), 401},
		{"idle over 8 hours", false, now.Add(time.Hour), now.Add(-8*time.Hour - time.Minute), 401},
		{"remembered, idle for days", true, now.Add(20 * 24 * time.Hour), now.Add(-9 * 24 * time.Hour), 200},
		{"remembered, past its end", true, now.Add(-time.Minute), now.Add(-time.Hour), 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := e.session(u, tc.remember)
			setTimes(key, tc.remember, tc.expires, tc.lastUsed)
			r := e.post("/api/v2/auth/logout", key, "")
			if r.Status != tc.want {
				t.Fatalf("status %d, want %d (%s)", r.Status, tc.want, r.Body)
			}
			if tc.want == 401 && e.keyExists(key) {
				t.Error("ended session not deleted")
			}
		})
	}
}

// ---- registration ----

func TestRegister(t *testing.T) {
	e := newEnv(t, nil)
	e.user("taken", "taken-password", store.UserTypeUser)
	n := 0
	// Each case comes from its own address so the registration limiter doesn't interfere
	register := func(username, email, password string) hresp {
		n++
		return e.postFrom(fmt.Sprintf("198.51.100.%d", n), "/api/v2/auth/local/register", "",
			js(map[string]any{"username": username, "email": email, "password": password}))
	}
	long := strings.Repeat("p", 256)
	cases := []struct {
		name, username, email, password string
		status                          int
		message                         string
	}{
		{"new account", "newbie", "Newbie@Example.COM", "newbie-password", 200, ""},
		{"password of 256 characters", "longpw", "longpw@example.com", long, 200, ""},
		{"password of 257 characters", "toolong", "toolong@example.com", long + "p", 400, "Password must be at most 256 characters"},
		{"password of 129 emoji", "emoji", "emoji@example.com", strings.Repeat("😀", 129), 400, "Password must be at most 256 characters"},
		{"one-character password", "shortpw", "shortpw@example.com", "x", 200, ""},
		{"empty password", "nopw", "nopw@example.com", "", 400, "ValidationException"},
		{"invalid username", "a", "a@example.com", "password", 400, "Usernames are 3 to 32 characters: letters, numbers, dots, dashes and underscores, starting with a letter or number"},
		{"invalid email", "bademail", "not-an-email", "password", 400, "Enter a valid email address"},
		{"username taken", "TAKEN", "other@example.com", "password", 409, "That username is taken"},
		{"email taken", "another", " TAKEN@example.com ", "password", 409, "An account already uses that email. Use \"Forgot password?\" to reset it."},
		{"missing email", "noemail", "", "password", 400, "ValidationException"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := register(tc.username, tc.email, tc.password)
			expectResp(t, tc.name, r, tc.status, tc.message)
			if tc.status != 200 {
				if r.str("key") != "" {
					t.Error("key returned for a failed registration")
				}
				return
			}
			u := e.local.FindLocalUser(NormalizeUsername(tc.username))
			if u == nil {
				t.Fatal("account not created")
			}
			if got, want := store.Deref(u.Email), NormalizeEmail(tc.email); got != want {
				t.Errorf("email = %q, want %q", got, want)
			}
			if store.Deref(u.Type) != store.UserTypeUser {
				t.Errorf("type = %q", store.Deref(u.Type))
			}
			if !VerifyPassword(tc.password, u.PasswordHash) {
				t.Error("stored hash doesn't match the password")
			}
			k := e.a.Store.AuthKeyByKey(r.str("key"))
			if k == nil || store.Deref(k.UserID) != u.ID {
				t.Fatal("no session for the new account")
			}
			if store.Deref(k.Remember) {
				t.Error("a new account's session must end with the browser")
			}
		})
	}
	// The new account can sign in
	expectResp(t, "sign in as new account", e.login("newbie", "newbie-password", false), 200, "")
}

func TestRegisterSwitches(t *testing.T) {
	body := js(map[string]any{"username": "newbie", "email": "newbie@example.com", "password": "newbie-password"})
	cases := []struct {
		name     string
		settings map[string]string
		status   int
		userType string
	}{
		{"on by default", nil, 200, store.UserTypeUser},
		{"registration off", map[string]string{"pastefy.localauth.registration": "false"}, 403, ""},
		{"local auth off", map[string]string{"pastefy.localauth": "false"}, 403, ""},
		{"local auth off overrides registration on", map[string]string{"pastefy.localauth": "false", "pastefy.localauth.registration": "true"}, 403, ""},
		{"access must be granted", map[string]string{"pastefy.grantaccessrequired": "TRUE"}, 200, store.UserTypeAwaitingAccess},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.settings)
			r := e.post("/api/v2/auth/local/register", "", body)
			expectResp(t, tc.name, r, tc.status, "")
			u := e.local.FindLocalUser("newbie")
			if tc.status != 200 {
				if r.str("exception") != "FeatureDisabledException" {
					t.Errorf("body %s", r.Body)
				}
				if u != nil {
					t.Error("account created while registration is off")
				}
				return
			}
			if u == nil || store.Deref(u.Type) != tc.userType {
				t.Errorf("account %+v, want type %s", u, tc.userType)
			}
		})
	}
}

func TestRegisterRateLimit(t *testing.T) {
	e := newEnv(t, nil)
	// Every attempt counts, even refused ones; the limit is 10 an hour per address
	for i := 0; i < 10; i++ {
		r := e.post("/api/v2/auth/local/register", "", js(map[string]any{"username": "x", "email": "x@example.com", "password": "pw"}))
		expectResp(t, fmt.Sprintf("attempt %d", i+1), r, 400, "")
	}
	r := e.post("/api/v2/auth/local/register", "", js(map[string]any{"username": "valid", "email": "valid@example.com", "password": "password"}))
	expectResp(t, "11th attempt", r, 429, "Too many registrations from your network. Try again later.")
	if e.local.FindLocalUser("valid") != nil {
		t.Error("account created while rate-limited")
	}
	r = e.postFrom("198.51.100.200", "/api/v2/auth/local/register", "", js(map[string]any{"username": "valid", "email": "valid@example.com", "password": "password"}))
	expectResp(t, "other address", r, 200, "")
}

// ---- password change ----

func TestChangePassword(t *testing.T) {
	const path = "/api/v2/auth/local/password"
	change := func(cur, next string) string {
		return js(map[string]any{"current_password": cur, "new_password": next})
	}

	t.Run("success signs out the other sessions", func(t *testing.T) {
		e := newEnv(t, nil)
		u := e.user("alice", "old-password", store.UserTypeUser)
		bob := e.user("bob", "bob-password", store.UserTypeUser)
		current := e.session(u, false)
		other := e.session(u, true)
		api := e.apiKey(u)
		bobSession := e.session(bob, false)

		r := e.post(path, current, change("old-password", "new-password"))
		expectResp(t, "change", r, 200, "")
		if r.Body != okEmpty {
			t.Errorf("body %s, want %s", r.Body, okEmpty)
		}
		if !e.keyExists(current) {
			t.Error("the session that changed the password was signed out")
		}
		if e.keyExists(other) {
			t.Error("another session survived the password change")
		}
		if !e.keyExists(api) {
			t.Error("API key deleted by the password change")
		}
		if !e.keyExists(bobSession) {
			t.Error("another user's session was deleted")
		}
		expectResp(t, "old password", e.login("alice", "old-password", false), 401, "")
		expectResp(t, "new password", e.login("alice", "new-password", false), 200, "")
	})

	t.Run("refusals", func(t *testing.T) {
		e := newEnv(t, nil)
		u := e.user("alice", "old-password", store.UserTypeUser)
		session := e.session(u, false)
		api := e.apiKey(u)
		oauth := &store.User{ID: "oauth001", Name: store.Ptr("g"), UniqueName: store.Ptr("g"), AuthID: store.Ptr("123"),
			AuthProvider: store.Ptr("GOOGLE"), Type: store.Ptr(store.UserTypeUser)}
		if err := e.a.Store.SaveUser(oauth); err != nil {
			t.Fatal(err)
		}
		oauthSession := e.session(oauth, false)
		cases := []struct {
			name, key, body string
			status          int
			message         string
		}{
			{"signed out", "", change("old-password", "new-password"), 401, "AuthenticationException"},
			{"API key", api, change("old-password", "new-password"), 403, "PermissionsDeniedException"},
			{"missing new password", session, `{"current_password":"old-password"}`, 400, "ValidationException"},
			{"empty current password", session, change("", "new-password"), 400, "ValidationException"},
			{"wrong current password", session, change("not-it", "new-password"), 400, "Current password is incorrect"},
			{"same password", session, change("old-password", "old-password"), 400, "New password must be different from the current one"},
			{"257 characters", session, change("old-password", strings.Repeat("n", 257)), 400, "Password must be at most 256 characters"},
			{"account without a local password", oauthSession, change("x", "y"), 400, "This account signs in with " + store.ProviderName("GOOGLE") + " and has no local password"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				expectResp(t, tc.name, e.post(path, tc.key, tc.body), tc.status, tc.message)
			})
		}
		// Nothing changed
		if !VerifyPassword("old-password", e.local.FindLocalUser("alice").PasswordHash) {
			t.Error("password changed by a refused request")
		}
		if !e.keyExists(session) {
			t.Error("session lost")
		}

		// 256 characters is accepted
		long := strings.Repeat("n", 256)
		expectResp(t, "256 characters", e.post(path, session, change("old-password", long)), 200, "")
		if !VerifyPassword(long, e.local.FindLocalUser("alice").PasswordHash) {
			t.Error("256-character password not stored")
		}
	})

	t.Run("wrong current passwords are rate-limited", func(t *testing.T) {
		e := newEnv(t, nil)
		u := e.user("alice", "old-password", store.UserTypeUser)
		session := e.session(u, false)
		for i := 0; i < 9; i++ {
			e.local.UserLimiter.RecordFailure("user:alice")
		}
		expectResp(t, "10th wrong", e.post(path, session, change("wrong", "new-password")), 400, "Current password is incorrect")
		expectResp(t, "blocked", e.post(path, session, change("old-password", "new-password")), 429, "Too many failed attempts. Try again in 15 minutes.")
		if !VerifyPassword("old-password", e.local.FindLocalUser("alice").PasswordHash) {
			t.Error("password changed while rate-limited")
		}
	})
}

func TestLoginLongUsernameNotRecorded(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-password-1", store.UserTypeUser)
	for _, n := range []int{65, 1000, 1 << 20} {
		expectResp(t, "long username", e.login(strings.Repeat("a", n), "x", false), 401, "Invalid username or password")
	}
	e.local.UserLimiter.mu.Lock()
	keys := len(e.local.UserLimiter.failures)
	e.local.UserLimiter.mu.Unlock()
	if keys != 0 {
		t.Errorf("usernames over %d characters were recorded as %d limiter keys", MaxSignInUsernameLength, keys)
	}
	// They still count against the address
	for i := 0; i < 17; i++ {
		e.login(strings.Repeat("b", 100), "x", false)
	}
	expectResp(t, "address limit", e.login(strings.Repeat("c", 100), "x", false), 429, "Too many failed sign-in attempts. Try again in 15 minutes.")
	// A 64-character name is still looked up and counted as usual
	e.local.IPLimiter.mu.Lock()
	e.local.IPLimiter.failures = map[string][]time.Time{}
	e.local.IPLimiter.mu.Unlock()
	expectResp(t, "64 characters", e.login(strings.Repeat("d", 64), "x", false), 401, "Invalid username or password")
	e.local.UserLimiter.mu.Lock()
	_, counted := e.local.UserLimiter.failures[userKey(strings.Repeat("d", 64), defaultIP)]
	e.local.UserLimiter.mu.Unlock()
	if !counted {
		t.Error("a 64-character username should still be counted")
	}
}
