package auth

// Password reset by emailed code: the HTTP flow with an in-process SMTP sink (smtpSink, from e2e_test.go) and the
// code store (IssueResetCode / CheckResetCode).

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

var mailedCode = regexp.MustCompile(`reset code is: ([A-Z0-9]{4}-[A-Z0-9]{4})`)

const (
	resetRequest = "/api/v2/auth/local/password-reset/request"
	resetVerify  = "/api/v2/auth/local/password-reset/verify"
	resetConfirm = "/api/v2/auth/local/password-reset/confirm"
)

// codeFromMail waits for the n-th mail and returns the code in it.
func (e *testEnv) codeFromMail(n int) (to, code string) {
	e.t.Helper()
	m := e.sink.wait(e.t, n)
	subject, body := m.parse(e.t)
	if subject != "Your Pastefy password reset code" {
		e.t.Errorf("subject %q", subject)
	}
	match := mailedCode.FindStringSubmatch(body)
	if match == nil {
		e.t.Fatal("no reset code in the mail body")
	}
	if !strings.Contains(body, "It expires in 15 minutes.") {
		e.t.Error("mail doesn't give the 15-minute expiry")
	}
	return m.To, match[1]
}

func (e *testEnv) resetCodeRows(u *store.User) []*store.PasswordResetCode {
	e.t.Helper()
	var rows []*store.PasswordResetCode
	if err := e.a.DB.Select(&rows, "SELECT * FROM `pastefy_password_reset_codes` WHERE `user_id` = ?", u.ID); err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func TestPasswordResetFlow(t *testing.T) {
	e := newMailEnv(t, nil)
	u := e.user("alice", "old-password", store.UserTypeUser)
	s1, s2 := e.session(u, false), e.session(u, true)
	api := e.apiKey(u)

	r := e.post(resetRequest, "", `{"email":"  ALICE@example.com "}`)
	expectResp(t, "request", r, 200, "If an account uses that email, we've sent it a reset code.")
	if r.JSON["success"] != true {
		t.Errorf("body %s", r.Body)
	}
	to, code := e.codeFromMail(0)
	if !strings.Contains(to, "alice@example.com") {
		t.Errorf("mail went to %q", to)
	}
	rows := e.resetCodeRows(u)
	if len(rows) != 1 {
		t.Fatalf("%d code rows, want 1", len(rows))
	}
	if strings.Contains(store.Deref(rows[0].CodeHash), strings.ReplaceAll(code, "-", "")) {
		t.Error("code stored in clear")
	}
	if exp := rows[0].ExpiresAt; exp == nil || exp.Before(time.Now().Add(14*time.Minute)) || exp.After(time.Now().Add(16*time.Minute)) {
		t.Errorf("code expires at %v, want in 15 minutes", exp)
	}

	verify := func(email, code string) hresp {
		return e.post(resetVerify, "", js(map[string]any{"email": email, "code": code}))
	}
	expectResp(t, "verify wrong code", verify("alice@example.com", "AAAA-AAAA"), 400, "That code is wrong or has expired")
	expectResp(t, "verify without code", e.post(resetVerify, "", `{"email":"alice@example.com"}`), 400, "That code is wrong or has expired")
	expectResp(t, "verify unknown email", verify("nobody@example.com", code), 400, "That code is wrong or has expired")
	// Lower case, spaces and no dash are accepted; verify doesn't use the code up
	loose := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	expectResp(t, "verify right code", verify("Alice@Example.com", loose), 200, "")
	expectResp(t, "verify again", verify("alice@example.com", code), 200, "")

	confirm := func(code, pw string) hresp {
		return e.post(resetConfirm, "", js(map[string]any{"email": "alice@example.com", "code": code, "new_password": pw}))
	}
	expectResp(t, "confirm 257 characters", confirm(code, strings.Repeat("r", 257)), 400, "Password must be at most 256 characters")
	expectResp(t, "confirm without password", e.post(resetConfirm, "", js(map[string]any{"email": "alice@example.com", "code": code})), 400, "Enter a password")
	expectResp(t, "confirm wrong code", confirm("BBBB-BBBB", "new-password"), 400, "That code is wrong or has expired")

	for i := 0; i < 10; i++ {
		e.local.UserLimiter.RecordFailure(userKey("alice", defaultIP))
	}
	long := strings.Repeat("r", 256)
	r = confirm(code, long)
	expectResp(t, "confirm", r, 200, "Your password has been changed. Sign in with the new password.")
	if r.Body != resetDone {
		t.Errorf("body %s", r.Body)
	}
	if e.local.UserLimiter.IsBlocked(userKey("alice", defaultIP)) {
		t.Error("sign-in limiter not reset by the password reset")
	}
	for _, k := range []string{s1, s2} {
		if e.keyExists(k) {
			t.Error("a session survived the password reset")
		}
	}
	if !e.keyExists(api) {
		t.Error("API key deleted by the password reset")
	}
	if len(e.resetCodeRows(u)) != 0 {
		t.Error("code not deleted after use")
	}

	// Single use
	expectResp(t, "code used twice", confirm(code, "another-password"), 400, "That code is wrong or has expired")
	expectResp(t, "verify used code", verify("alice@example.com", code), 400, "That code is wrong or has expired")

	expectResp(t, "old password", e.login("alice", "old-password", false), 401, "")
	expectResp(t, "new password", e.login("alice", long, false), 200, "")
}

func TestPasswordResetRequestValidation(t *testing.T) {
	e := newMailEnv(t, nil)
	cases := []struct {
		name, body string
		status     int
		message    string
	}{
		{"missing email", `{}`, 400, "ValidationException"},
		{"empty email", `{"email":""}`, 400, "ValidationException"},
		{"object email", `{"email":{}}`, 400, "MapperWrongTypeException"},
		{"array code", `{"email":"a@example.com","code":[1]}`, 400, "MapperWrongTypeException"},
		{"object new_password", `{"email":"a@example.com","new_password":{}}`, 400, "MapperWrongTypeException"},
		// Invalid and unknown addresses get the same answer as known ones
		{"invalid email", `{"email":"not-an-email"}`, 200, "If an account uses that email, we've sent it a reset code."},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := e.postFrom("198.51.100."+string(rune('1'+i)), resetRequest, "", tc.body)
			expectResp(t, tc.name, r, tc.status, tc.message)
		})
	}
	for _, path := range []string{resetVerify, resetConfirm} {
		expectResp(t, path+" without email", e.post(path, "", `{"code":"AAAA-AAAA"}`), 400, "ValidationException")
		expectResp(t, path+" object code", e.post(path, "", `{"email":"a@example.com","code":{}}`), 400, "MapperWrongTypeException")
		expectResp(t, path+" object password", e.post(path, "", `{"email":"a@example.com","new_password":[]}`), 400, "MapperWrongTypeException")
	}
}

func TestPasswordResetDisabled(t *testing.T) {
	cases := []struct {
		name     string
		settings map[string]string
	}{
		{"SMTP not configured", nil},
		{"SMTP_FROM missing", map[string]string{"smtp.host": "127.0.0.1"}},
		{"local auth off", map[string]string{"smtp.host": "127.0.0.1", "smtp.from": "p@example.com", "pastefy.localauth": "false"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.settings)
			if e.a.PasswordResetEnabled() {
				t.Fatal("password reset reported on")
			}
			for _, path := range []string{resetRequest, resetVerify, resetConfirm} {
				expectResp(t, path, e.post(path, "", `{"email":"a@example.com"}`), 403, "FeatureDisabledException")
			}
		})
	}
	if e := newMailEnv(t, nil); !e.a.PasswordResetEnabled() {
		t.Error("password reset off with SMTP configured")
	}
}

func TestPasswordResetLimits(t *testing.T) {
	e := newMailEnv(t, nil)
	e.user("alice", "old-password", store.UserTypeUser)

	// Three mails an hour per address; later requests get the same answer but send nothing
	for i := 0; i < 3; i++ {
		r := e.postFrom("198.51.100.1", resetRequest, "", `{"email":"alice@example.com"}`)
		expectResp(t, "request", r, 200, "")
		e.codeFromMail(i) // wait, so the requests don't overlap
	}
	if !e.local.ResetEmailLimiter.IsBlocked("email:alice@example.com") {
		t.Error("email address not limited after three requests")
	}
	r := e.postFrom("198.51.100.1", resetRequest, "", `{"email":"ALICE@example.com"}`)
	expectResp(t, "fourth request", r, 200, "If an account uses that email, we've sent it a reset code.")

	// Ten requests an hour per client address
	for i := 0; i < 10; i++ {
		e.local.ResetIPLimiter.RecordFailure("ip:198.51.100.2")
	}
	r = e.postFrom("198.51.100.2", resetRequest, "", `{"email":"someone@example.com"}`)
	expectResp(t, "address limit", r, 429, "Too many reset requests from your network. Try again later.")
}

func TestSendResetCodeSkips(t *testing.T) {
	e := newMailEnv(t, nil)
	blocked := e.user("blocked", "blocked-password", store.UserTypeBlocked)
	// Called directly (it runs off the request in the server), so nothing is left running after the test
	e.h.sendResetCode("nobody@example.com")
	e.h.sendResetCode("blocked@example.com")
	if len(e.resetCodeRows(blocked)) != 0 {
		t.Error("reset code issued for a blocked account")
	}
	if n := e.sink.count(); n != 0 {
		t.Errorf("%d mails sent, want 0", n)
	}
	// A local account found by email gets a mail
	u := e.user("alice", "old-password", store.UserTypeUser)
	e.h.sendResetCode("alice@example.com")
	if len(e.resetCodeRows(u)) != 1 || e.sink.count() != 1 {
		t.Error("no code issued and mailed for a local account")
	}
}

func TestSendResetCodeMailFailure(t *testing.T) {
	// SMTP on a closed port: the code is saved but the mail fails, which is logged without the code
	e := newEnv(t, map[string]string{"smtp.host": "127.0.0.1", "smtp.port": "1", "smtp.security": "none", "smtp.from": "p@example.com"})
	u := e.user("alice", "old-password", store.UserTypeUser)
	logs := captureLog(t)
	e.h.sendResetCode("alice@example.com")
	if !strings.Contains(logs.String(), "Password reset email could not be sent") {
		t.Errorf("failure not logged: %q", logs.String())
	}
	if mailedCode.MatchString(logs.String()) || regexp.MustCompile(`[A-Z0-9]{4}-[A-Z0-9]{4}`).MatchString(logs.String()) {
		t.Error("reset code written to the log")
	}
	if len(e.resetCodeRows(u)) != 1 {
		t.Error("code not saved")
	}
}

// ---- code store ----

func TestResetCodes(t *testing.T) {
	e := newEnv(t, nil)
	u := testapp.User(t, e.a, "alice001", "alice")
	other := testapp.User(t, e.a, "bob00001", "bob")
	codeShape := regexp.MustCompile(`^[` + codeAlphabet + `]{4}-[` + codeAlphabet + `]{4}$`)
	issue := func(u *store.User) string {
		t.Helper()
		c, err := e.local.IssueResetCode(u)
		if err != nil {
			t.Fatal(err)
		}
		if !codeShape.MatchString(c) {
			t.Fatalf("code %q isn't XXXX-XXXX from the code alphabet", c)
		}
		return c
	}
	check := func(u *store.User, code string, consume bool) bool { return e.local.CheckResetCode(u, &code, consume) }

	t.Run("nil user or code", func(t *testing.T) {
		code := issue(u)
		if e.local.CheckResetCode(nil, &code, false) || e.local.CheckResetCode(u, nil, false) {
			t.Error("accepted")
		}
	})

	t.Run("no code issued", func(t *testing.T) {
		if check(other, "AAAA-AAAA", false) {
			t.Error("accepted without a code")
		}
	})

	t.Run("check without consuming, then consume", func(t *testing.T) {
		code := issue(u)
		if !check(u, code, false) || !check(u, code, false) {
			t.Fatal("right code refused")
		}
		if check(other, code, false) {
			t.Error("code worked for another user")
		}
		if !check(u, code, true) {
			t.Fatal("right code refused on use")
		}
		if check(u, code, false) {
			t.Error("code works after use")
		}
	})

	t.Run("a new code replaces the old one", func(t *testing.T) {
		first := issue(u)
		second := issue(u)
		if len(e.resetCodeRows(u)) != 1 {
			t.Errorf("%d rows", len(e.resetCodeRows(u)))
		}
		if first != second && check(u, first, false) {
			t.Error("replaced code still works")
		}
		if !check(u, second, false) {
			t.Error("new code refused")
		}
	})

	t.Run("expired", func(t *testing.T) {
		code := issue(u)
		if _, err := e.a.DB.Exec("UPDATE `pastefy_password_reset_codes` SET `expires_at` = ? WHERE `user_id` = ?",
			time.Now().Add(-time.Second), u.ID); err != nil {
			t.Fatal(err)
		}
		if check(u, code, false) {
			t.Error("expired code accepted")
		}
		if len(e.resetCodeRows(u)) != 0 {
			t.Error("expired code not deleted")
		}
	})

	t.Run("no expiry stored", func(t *testing.T) {
		code := issue(u)
		e.a.DB.Exec("UPDATE `pastefy_password_reset_codes` SET `expires_at` = NULL WHERE `user_id` = ?", u.ID)
		if check(u, code, false) {
			t.Error("code without expiry accepted")
		}
	})

	t.Run("wrong guesses delete the code", func(t *testing.T) {
		code := issue(u)
		for i := 1; i < ResetCodeMaxAttempts; i++ {
			if check(u, "ZZZZ-ZZZZ", false) {
				t.Fatal("wrong code accepted")
			}
			rows := e.resetCodeRows(u)
			if len(rows) != 1 || store.Deref(rows[0].Attempts) != i {
				t.Fatalf("after %d wrong guesses: %d rows, attempts %v", i, len(rows), rows)
			}
		}
		// A right guess still works before the limit
		if !check(u, code, false) {
			t.Fatal("right code refused after 4 wrong guesses")
		}
		check(u, "ZZZZ-ZZZZ", false) // the fifth
		if len(e.resetCodeRows(u)) != 0 {
			t.Error("code not deleted after 5 wrong guesses")
		}
		if check(u, code, false) {
			t.Error("right code accepted after 5 wrong guesses")
		}
	})

	t.Run("stored attempts at the limit", func(t *testing.T) {
		code := issue(u)
		e.a.DB.Exec("UPDATE `pastefy_password_reset_codes` SET `attempts` = ? WHERE `user_id` = ?", ResetCodeMaxAttempts, u.ID)
		if check(u, code, false) {
			t.Error("code with used-up attempts accepted")
		}
		if len(e.resetCodeRows(u)) != 0 {
			t.Error("code not deleted")
		}
	})
}

// TestResetCodeConcurrentIssue checks that two reset requests at once (a double click on "Send code") leave exactly
// one live code for the user.
func TestResetCodeConcurrentIssue(t *testing.T) {
	e := newEnv(t, nil)
	u := testapp.User(t, e.a, "alice001", "alice")
	for round := 0; round < 20; round++ {
		var wg sync.WaitGroup
		codes := make([]string, 2)
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := e.local.IssueResetCode(u)
				if err != nil {
					t.Error(err)
				}
				codes[i] = c
			}()
		}
		wg.Wait()
		if n := len(e.resetCodeRows(u)); n != 1 {
			t.Fatalf("round %d: %d reset codes stored for one user, want 1", round, n)
		}
	}
}
