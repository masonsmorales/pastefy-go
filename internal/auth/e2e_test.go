package auth

// End-to-end tests against a built pastefy binary: local sign-in, registration, password change, sign-out, password
// reset by email (with an SMTP sink), the feature switches, the bootstrap admin account and "pastefy admin
// set-password". They are skipped unless PASTEFY_E2E_BINARY names the binary:
//
//	go build -o /tmp/pastefy ./cmd/pastefy
//	PASTEFY_E2E_BINARY=/tmp/pastefy go test ./internal/auth -run E2E -v
//
// By default each server gets a fresh SQLite file. Set PASTEFY_E2E_MYSQL=<database> to use MariaDB/MySQL on
// 127.0.0.1 instead (user pastefy/pastefy for the server, root over the socket /run/mysqld/mysqld.sock (PASTEFY_E2E_MYSQL_SOCKET) to recreate the database; the
// database is dropped and recreated). PASTEFY_E2E_PORT sets the HTTP port (default 18101).

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"
)

// ---- SMTP sink ----

type sinkMail struct {
	From, To string
	Data     string
}

// smtpSink is a minimal SMTP server that accepts every message.
type smtpSink struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs []sinkMail
}

func newSMTPSink(t *testing.T) *smtpSink {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpSink{ln: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *smtpSink) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *smtpSink) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := func(line string) { conn.Write([]byte(line + "\r\n")) }
	w("220 sink ESMTP")
	var cur sinkMail
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(cmd, "EHLO"):
			w("250-sink")
			w("250 8BITMIME")
		case strings.HasPrefix(cmd, "HELO"):
			w("250 sink")
		case strings.HasPrefix(cmd, "MAIL FROM:"):
			cur = sinkMail{From: strings.TrimSpace(line[10:])}
			w("250 OK")
		case strings.HasPrefix(cmd, "RCPT TO:"):
			cur.To = strings.TrimSpace(line[8:])
			w("250 OK")
		case cmd == "DATA":
			w("354 go ahead")
			var data strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" || l == ".\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, "."))
			}
			cur.Data = data.String()
			s.mu.Lock()
			s.msgs = append(s.msgs, cur)
			s.mu.Unlock()
			w("250 queued")
		case cmd == "QUIT":
			w("221 bye")
			return
		default:
			w("250 OK")
		}
	}
}

// wait returns the n-th message (from 0), waiting up to 10 seconds.
func (s *smtpSink) wait(t *testing.T, n int) sinkMail {
	t.Helper()
	for i := 0; i < 100; i++ {
		s.mu.Lock()
		if len(s.msgs) > n {
			m := s.msgs[n]
			s.mu.Unlock()
			return m
		}
		s.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no mail #%d arrived", n+1)
	return sinkMail{}
}

func (s *smtpSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.msgs)
}

// parse returns the subject and the decoded text body.
func (m sinkMail) parse(t *testing.T) (subject, body string) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(m.Data))
	if err != nil {
		t.Fatal(err)
	}
	var rd io.Reader = msg.Body
	if strings.EqualFold(msg.Header.Get("Content-Transfer-Encoding"), "quoted-printable") {
		rd = quotedprintable.NewReader(rd)
	}
	b, _ := io.ReadAll(rd)
	dec := new(mime.WordDecoder)
	subject, err = dec.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	return subject, strings.ReplaceAll(string(b), "\r\n", "\n")
}

// ---- server under test ----

type e2eEnv struct {
	t      *testing.T
	bin    string
	port   int
	mysql  string // database name, or "" for SQLite
	dir    string // working directory of the server (fresh per database)
	dbFile string
	cmd    *exec.Cmd
	base   string
}

func newE2E(t *testing.T) *e2eEnv {
	bin := os.Getenv("PASTEFY_E2E_BINARY")
	if bin == "" {
		t.Skip("PASTEFY_E2E_BINARY not set")
	}
	port := 18101
	if p := os.Getenv("PASTEFY_E2E_PORT"); p != "" {
		fmt.Sscan(p, &port)
	}
	e := &e2eEnv{t: t, bin: bin, port: port, mysql: os.Getenv("PASTEFY_E2E_MYSQL")}
	e.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	t.Cleanup(e.stop)
	return e
}

// fresh starts over with an empty database and a new working directory.
func (e *e2eEnv) fresh() {
	e.stop()
	e.dir = e.t.TempDir()
	if e.mysql != "" {
		root, err := sql.Open("mysql", "root@unix("+mysqlSocket()+")/")
		if err != nil {
			e.t.Fatal(err)
		}
		defer root.Close()
		for _, q := range []string{"DROP DATABASE IF EXISTS `" + e.mysql + "`", "CREATE DATABASE `" + e.mysql + "`"} {
			if _, err := root.Exec(q); err != nil {
				e.t.Fatal(err)
			}
		}
	} else {
		e.dbFile = filepath.Join(e.dir, "pastefy.sqlite")
	}
}

func (e *e2eEnv) baseEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TZ=UTC",
		fmt.Sprintf("HTTP_SERVER_PORT=%d", e.port), "SERVER_NAME=" + e.base}
	if e.mysql != "" {
		env = append(env, "DATABASE_DRIVER=mysql", "DATABASE_HOST=127.0.0.1", "DATABASE_NAME="+e.mysql,
			"DATABASE_USER=pastefy", "DATABASE_PASSWORD=pastefy")
	} else {
		env = append(env, "DATABASE_DRIVER=sqlite", "DATABASE_FILE="+e.dbFile)
	}
	return env
}

// start runs "pastefy start" with extra environment variables and waits until it answers. It returns the log path.
func (e *e2eEnv) start(extra ...string) string {
	e.t.Helper()
	e.stop()
	if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", e.port)); err == nil {
		c.Close()
		e.t.Fatalf("port %d is already in use (set PASTEFY_E2E_PORT)", e.port)
	}
	logPath := filepath.Join(e.dir, fmt.Sprintf("server-%d.log", time.Now().UnixNano()))
	f, err := os.Create(logPath)
	if err != nil {
		e.t.Fatal(err)
	}
	cmd := exec.Command(e.bin, "start")
	cmd.Dir = e.dir
	cmd.Env = append(e.baseEnv(), extra...)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.cmd = cmd
	for i := 0; i < 100; i++ {
		time.Sleep(100 * time.Millisecond)
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", e.port)); err == nil {
			c.Close()
			return logPath
		}
	}
	b, _ := os.ReadFile(logPath)
	e.t.Fatalf("server didn't start:\n%s", b)
	return ""
}

func (e *e2eEnv) stop() {
	if e.cmd != nil && e.cmd.Process != nil {
		e.cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { e.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			e.cmd.Process.Kill()
			<-done
		}
		e.cmd = nil
	}
}

// cli runs "pastefy <args>" (from another directory, like the Java test) and returns its combined output and exit
// code.
func (e *e2eEnv) cli(stdin string, extra []string, args ...string) (string, int) {
	e.t.Helper()
	cmd := exec.Command(e.bin, args...)
	cmd.Dir = e.t.TempDir()
	cmd.Env = append(e.baseEnv(), extra...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	// A binary built without the web app says so on every command (shared startup code); that line isn't ours
	var lines []string
	for _, l := range strings.SplitAfter(string(out), "\n") {
		if !strings.HasPrefix(l, "The web app isn't built into this binary") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, ""), code
}

func (e *e2eEnv) db() *sql.DB {
	e.t.Helper()
	var db *sql.DB
	var err error
	if e.mysql != "" {
		db, err = sql.Open("mysql", "pastefy:pastefy@tcp(127.0.0.1:3306)/"+e.mysql+"?parseTime=true")
	} else {
		db, err = sql.Open("sqlite", "file:"+e.dbFile+"?_pragma=busy_timeout(10000)")
	}
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { db.Close() })
	return db
}

func (e *e2eEnv) scalar(q string, args ...any) string {
	e.t.Helper()
	db := e.db()
	var v sql.NullString
	if err := db.QueryRow(q, args...).Scan(&v); err != nil && err != sql.ErrNoRows {
		e.t.Fatalf("%s: %v", q, err)
	}
	return v.String
}

func (e *e2eEnv) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.db().Exec(q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

type resp struct {
	Status int
	Body   string
	JSON   map[string]any
}

func (r resp) str(key string) string {
	s, _ := r.JSON[key].(string)
	return s
}

func (e *e2eEnv) post(path, key, body string) resp {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	r := resp{Status: res.StatusCode, Body: string(b)}
	json.Unmarshal(b, &r.JSON)
	return r
}

func js(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// expect checks the status and the exact body (key values replaced by "<key>").
func (e *e2eEnv) expect(name string, r resp, status int, body string) {
	e.t.Helper()
	got := r.Body
	if k := r.str("key"); k != "" {
		got = strings.Replace(got, k, "<key>", 1)
	}
	if r.Status != status || got != body {
		e.t.Errorf("%s: got %d %s, want %d %s", name, r.Status, got, status, body)
	}
}

func (e *e2eEnv) login(user, pw string, remember bool) resp {
	return e.post("/api/v2/auth/local/login", "", js(map[string]any{"username": user, "password": pw, "remember": remember}))
}

// signedIn probes a key without side effects: the password route answers 401 for a dead key and a validation error
// for a live one.
func (e *e2eEnv) signedIn(key string) bool {
	return e.post("/api/v2/auth/local/password", key, "{}").Status != 401
}

func (e *e2eEnv) apiKey(userID string) string {
	key := strings.Repeat("A", 20) + fmt.Sprint(time.Now().UnixNano())
	key = (key + strings.Repeat("k", 60))[:60]
	e.exec("INSERT INTO pastefy_auth_keys (`key`, user_id, type, created_at, updated_at) VALUES (?, ?, 'API', ?, ?)",
		key, userID, time.Now().UTC().Format("2006-01-02 15:04:05"), time.Now().UTC().Format("2006-01-02 15:04:05"))
	return key
}

func readFile(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	okKey        = `{"success":true,"key":"<key>"}`
	okEmpty      = `{"success":true}`
	validation   = `{"success":false,"exception":"ValidationException","error":true,"exists":false}`
	notAuth      = `{"success":false,"exception":"AuthenticationException","message":"Not authenticated","error":true,"exists":false}`
	featureOff   = `{"success":false,"exception":"FeatureDisabledException","message":"Feature disabled","error":true,"exists":false}`
	permDenied   = `{"success":false,"exception":"PermissionsDeniedException","message":"Permission denied","error":true,"exists":false}`
	badLogin     = `{"success":false,"message":"Invalid username or password"}`
	resetSent    = `{"success":true,"message":"If an account uses that email, we've sent it a reset code."}`
	codeWrong    = `{"success":false,"message":"That code is wrong or has expired"}`
	resetDone    = `{"success":true,"message":"Your password has been changed. Sign in with the new password."}`
	usernameRule = `{"success":false,"message":"Usernames are 3 to 32 characters: letters, numbers, dots, dashes and underscores, starting with a letter or number"}`
)

func TestE2ELocalAuth(t *testing.T) {
	e := newE2E(t)
	sink := newSMTPSink(t)
	e.fresh()
	logPath := e.start("PASTEFY_LOCAL_ADMIN_PASSWORD=Env-Admin-Pass-1", "SMTP_HOST=127.0.0.1",
		fmt.Sprintf("SMTP_PORT=%d", sink.port()), "SMTP_SECURITY=none", "SMTP_FROM=Pastefy <noreply@example.com>")
	logText := readFile(t, logPath)
	for _, want := range []string{
		"ADDED local as auth provider (registration on) (password reset by email on)",
		"LOCAL AUTH: created local admin account 'admin' with the password from PASTEFY_LOCAL_ADMIN_PASSWORD.",
	} {
		if !strings.Contains(logText, want) {
			t.Errorf("log lacks %q:\n%s", want, logText)
		}
	}
	if strings.Contains(logText, "Env-Admin-Pass-1") {
		t.Error("admin password in the log")
	}
	registrations := 0
	reg := func(u, em, pw string) resp {
		registrations++
		return e.post("/api/v2/auth/local/register", "", js(map[string]any{"username": u, "email": em, "password": pw}))
	}

	// Registration
	r := reg(" Alice.W ", "Alice@Example.COM", "alice-pass-1")
	e.expect("register", r, 200, okKey)
	aliceKey := r.str("key")
	if len(aliceKey) != 60 {
		t.Errorf("key length %d", len(aliceKey))
	}
	aliceID := e.scalar("SELECT id FROM pastefy_users WHERE auth_id = 'alice.w'")
	var row []string
	for _, col := range []string{"name", "unique_name", "email", "auth_provider", "type"} {
		row = append(row, e.scalar("SELECT "+col+" FROM pastefy_users WHERE id = ?", aliceID))
	}
	if got := strings.Join(row, "|"); got != "alice.w|alicew|alice@example.com|LOCAL|USER" {
		t.Errorf("user row %q", got)
	}
	if got := e.scalar("SELECT COUNT(*) FROM pastefy_auth_keys WHERE user_id = ? AND type = 'USER' AND remember = ?", aliceID, false); got != "1" {
		t.Errorf("register session not a browser session without remember: %s", got)
	}
	e.expect("register bad username", reg("ab", "x@example.com", "pw"), 400, usernameRule)
	e.expect("register bad email", reg("bobby", "bobby@example", "pw"), 400, `{"success":false,"message":"Enter a valid email address"}`)
	e.expect("register long password", reg("bobby", "bobby@example.com", strings.Repeat("x", 257)), 400, `{"success":false,"message":"Password must be at most 256 characters"}`)
	e.expect("register taken", reg("ALICE.W", "other@example.com", "pw"), 409, `{"success":false,"message":"That username is taken"}`)
	e.expect("register email used", reg("alice2", " alice@example.com", "pw"), 409, `{"success":false,"message":"An account already uses that email. Use \"Forgot password?\" to reset it."}`)
	e.expect("register missing password", e.post("/api/v2/auth/local/register", "", `{"username":"bobby","email":"b@example.com"}`), 400, validation)
	e.expect("register empty password", e.post("/api/v2/auth/local/register", "", `{"username":"bobby","email":"b@example.com","password":""}`), 400, validation)
	e.expect("register broken JSON", e.post("/api/v2/auth/local/register", "", `{bad`), 400, `{"success":false,"exception":"ParseException","error":true,"exists":false}`)
	e.expect("register unique name collision", reg("alice-w", "aw@example.com", "pw"), 200, okKey)
	if got := e.scalar("SELECT unique_name FROM pastefy_users WHERE auth_id = 'alice-w'"); got != "alicew1" {
		t.Errorf("unique name %q, want alicew1", got)
	}

	// Sign-in
	e.expect("login", e.login("alice.w", "alice-pass-1", false), 200, okKey)
	e.expect("login remember", e.login("  ALICE.W", "alice-pass-1", true), 200, okKey)
	if got := e.scalar("SELECT COUNT(*) FROM pastefy_auth_keys WHERE user_id = ? AND remember = ?", aliceID, true); got != "1" {
		t.Errorf("remembered sessions: %s", got)
	}
	e.expect("login wrong password", e.login("alice.w", "nope", false), 401, badLogin)
	e.expect("login unknown user", e.login("nobody", "nope", false), 401, badLogin)
	e.expect("login invalid username", e.login("a b", "nope", false), 401, badLogin)
	e.expect("login missing password", e.post("/api/v2/auth/local/login", "", `{"username":"alice.w"}`), 400, validation)
	e.expect("login number password", e.post("/api/v2/auth/local/login", "", `{"username":"alice.w","password":123}`), 401, badLogin)
	e.expect("login object password", e.post("/api/v2/auth/local/login", "", `{"username":"alice.w","password":{}}`), 400, `{"success":false,"exception":"MapperWrongTypeException","error":true,"exists":false}`)
	e.expect("login remember as string", e.post("/api/v2/auth/local/login", "", `{"username":"alice.w","password":"alice-pass-1","remember":"true"}`), 200, okKey)
	e.expect("admin login", e.login("admin", "Env-Admin-Pass-1", false), 200, okKey)

	// Blocked account
	e.expect("register carol", reg("carol", "carol@example.com", "carol-pass"), 200, okKey)
	e.exec("UPDATE pastefy_users SET type = 'BLOCKED' WHERE auth_id = 'carol'")
	e.expect("blocked login", e.login("carol", "carol-pass", false), 403, `{"success":false,"message":"This account is blocked"}`)

	// Change password
	alice2 := e.login("alice.w", "alice-pass-1", false).str("key")
	api := e.apiKey(aliceID)
	pw := func(key, cur, nw string) resp {
		return e.post("/api/v2/auth/local/password", key, js(map[string]any{"current_password": cur, "new_password": nw}))
	}
	e.expect("change without key", pw("", "a", "b"), 401, notAuth)
	e.expect("change with API key", pw(api, "alice-pass-1", "x"), 403, permDenied)
	e.expect("change wrong current", pw(aliceKey, "wrong", "x"), 400, `{"success":false,"message":"Current password is incorrect"}`)
	e.expect("change same", pw(aliceKey, "alice-pass-1", "alice-pass-1"), 400, `{"success":false,"message":"New password must be different from the current one"}`)
	e.expect("change too long", pw(aliceKey, "alice-pass-1", strings.Repeat("😀", 129)), 400, `{"success":false,"message":"Password must be at most 256 characters"}`)
	e.expect("change missing", e.post("/api/v2/auth/local/password", aliceKey, `{"current_password":"x"}`), 400, validation)
	e.expect("change ok", pw(aliceKey, "alice-pass-1", strings.Repeat("😀", 128)), 200, okEmpty)
	if !e.signedIn(aliceKey) || e.signedIn(alice2) || !e.signedIn(api) {
		t.Error("password change must keep this session and API keys and sign out the other sessions")
	}
	e.expect("login new password", e.login("alice.w", strings.Repeat("😀", 128), false), 200, okKey)
	oauthID := "OAuthU01"
	e.exec("INSERT INTO pastefy_users (id, name, unique_name, auth_id, auth_provider, type, created_at, updated_at) VALUES (?, 'g', 'guser', '123', 'GOOGLE', 'USER', '2026-01-01 00:00:00', '2026-01-01 00:00:00')", oauthID)
	gKey := e.apiKey(oauthID)
	e.exec("UPDATE pastefy_auth_keys SET type = 'USER' WHERE `key` = ?", gKey)
	e.expect("change on OAuth account", pw(gKey, "a", "b"), 400, `{"success":false,"message":"This account signs in with google and has no local password"}`)

	// Sign-out
	e.expect("logout API key", e.post("/api/v2/auth/logout", api, ""), 200, okEmpty)
	if !e.signedIn(api) {
		t.Error("logout must not delete API keys")
	}
	e.expect("logout", e.post("/api/v2/auth/logout", aliceKey, ""), 200, okEmpty)
	if e.signedIn(aliceKey) {
		t.Error("session still works after logout")
	}
	e.expect("logout signed out", e.post("/api/v2/auth/logout", "", ""), 401, notAuth)

	// Password reset
	e.expect("reset request", e.post("/api/v2/auth/local/password-reset/request", "", `{"email":" ALICE@example.com "}`), 200, resetSent)
	m := sink.wait(t, 0)
	subject, body := m.parse(t)
	if subject != "Your Pastefy password reset code" || m.To != "<alice@example.com>" {
		t.Errorf("mail subject %q to %q", subject, m.To)
	}
	code := regexp.MustCompile(`Your password reset code is: ([A-Z0-9]{4}-[A-Z0-9]{4})`).FindStringSubmatch(body)
	if code == nil {
		t.Fatalf("no code in mail:\n%s", body)
	}
	wantBody := "Hello alice.w,\n\nYour password reset code is: " + code[1] + "\n\nIt expires in 15 minutes. If you didn't ask to reset your password, you can ignore this email.\n"
	if body != wantBody {
		t.Errorf("mail body:\n%q\nwant\n%q", body, wantBody)
	}
	if strings.Trim(strings.ReplaceAll(code[1], "-", ""), codeAlphabet) != "" {
		t.Errorf("code %q uses letters outside the alphabet", code[1])
	}
	if got := e.scalar("SELECT code_hash FROM pastefy_password_reset_codes WHERE user_id = ?", aliceID); got != hashCode(strings.ReplaceAll(code[1], "-", "")) {
		t.Errorf("stored hash %q", got)
	}
	reset := func(step, body string) resp { return e.post("/api/v2/auth/local/password-reset/"+step, "", body) }
	e.expect("verify wrong", reset("verify", `{"email":"alice@example.com","code":"AAAA-AAAA"}`), 400, codeWrong)
	e.expect("verify no code", reset("verify", `{"email":"alice@example.com"}`), 400, codeWrong)
	lower := strings.ToLower(strings.ReplaceAll(code[1], "-", " "))
	e.expect("verify right", reset("verify", `{"email":"alice@example.com","code":"`+lower+`"}`), 200, okEmpty)
	e.expect("confirm no password", reset("confirm", `{"email":"alice@example.com","code":"`+code[1]+`"}`), 400, `{"success":false,"message":"Enter a password"}`)
	alice3 := e.login("alice.w", strings.Repeat("😀", 128), true).str("key")
	e.expect("confirm", reset("confirm", `{"email":"alice@example.com","code":"`+code[1]+`","new_password":"reset-pass-1"}`), 200, resetDone)
	if e.signedIn(alice3) || !e.signedIn(api) {
		t.Error("reset must sign out browser sessions and keep API keys")
	}
	e.expect("code reused", reset("confirm", `{"email":"alice@example.com","code":"`+code[1]+`","new_password":"again"}`), 400, codeWrong)
	e.expect("login after reset", e.login("alice.w", "reset-pass-1", false), 200, okKey)

	// Five wrong guesses delete the code
	e.expect("reset request 2", reset("request", `{"email":"alice@example.com"}`), 200, resetSent)
	_, body = sink.wait(t, 1).parse(t)
	code2 := regexp.MustCompile(`code is: (\S+)`).FindStringSubmatch(body)[1]
	for i := 0; i < 5; i++ {
		reset("verify", `{"email":"alice@example.com","code":"WRONG"}`)
	}
	e.expect("code deleted after 5 wrong guesses", reset("verify", `{"email":"alice@example.com","code":"`+code2+`"}`), 400, codeWrong)
	if got := e.scalar("SELECT COUNT(*) FROM pastefy_password_reset_codes"); got != "0" {
		t.Errorf("codes left: %s", got)
	}
	// Expired code
	e.expect("reset request 3", reset("request", `{"email":"alice@example.com"}`), 200, resetSent)
	_, body = sink.wait(t, 2).parse(t)
	code3 := regexp.MustCompile(`code is: (\S+)`).FindStringSubmatch(body)[1]
	e.exec("UPDATE pastefy_password_reset_codes SET expires_at = ?", time.Now().Add(-time.Minute).UTC().Format("2006-01-02 15:04:05"))
	e.expect("expired code", reset("verify", `{"email":"alice@example.com","code":"`+code3+`"}`), 400, codeWrong)
	// Per-email limit: 3 an hour, the response stays the same
	e.expect("reset request 4", reset("request", `{"email":"alice@example.com"}`), 200, resetSent)
	time.Sleep(500 * time.Millisecond)
	if sink.count() != 3 {
		t.Errorf("4th reset request for one address sent a mail (%d mails)", sink.count())
	}
	e.expect("reset unknown address", reset("request", `{"email":"nobody@example.com"}`), 200, resetSent)
	e.expect("reset invalid address", reset("request", `{"email":"not-an-address"}`), 200, resetSent)
	e.expect("reset blocked account", reset("request", `{"email":"carol@example.com"}`), 200, resetSent)
	e.expect("reset missing email", reset("request", `{}`), 400, validation)
	time.Sleep(500 * time.Millisecond)
	if sink.count() != 3 {
		t.Errorf("mails for unknown, invalid or blocked addresses: %d", sink.count())
	}

	// Limits
	for registrations < 10 {
		reg(fmt.Sprintf("filler%d", registrations), fmt.Sprintf("filler%d@example.com", registrations), "pw")
	}
	e.expect("registration limit", reg("toomany", "toomany@example.com", "pw"), 429, `{"success":false,"message":"Too many registrations from your network. Try again later."}`)
	for i := 0; i < 10; i++ {
		e.login("admin", "wrong", false)
	}
	e.expect("sign-in limit per user", e.login("admin", "Env-Admin-Pass-1", false), 429, `{"success":false,"message":"Too many failed sign-in attempts. Try again in 15 minutes."}`)
	e.expect("other users unaffected", e.login("alice.w", "reset-pass-1", false), 200, okKey)
	for i := 0; i < 10; i++ {
		e.login(fmt.Sprintf("u%d", i), "wrong", false)
	}
	e.expect("sign-in limit per IP", e.login("alice.w", "reset-pass-1", false), 429, `{"success":false,"message":"Too many failed sign-in attempts. Try again in 15 minutes."}`)
	for i := 0; i < 5; i++ {
		reset("request", fmt.Sprintf(`{"email":"x%d@example.com"}`, i))
	}
	e.expect("reset limit per IP", reset("request", `{"email":"y@example.com"}`), 429, `{"success":false,"message":"Too many reset requests from your network. Try again later."}`)
}

func TestE2EFeatureSwitches(t *testing.T) {
	e := newE2E(t)
	e.fresh()
	logPath := e.start("PASTEFY_LOCAL_AUTH=false", "PASTEFY_LOCAL_ADMIN_PASSWORD=whatever-1")
	for _, p := range []string{"login", "password", "register", "password-reset/request", "password-reset/verify", "password-reset/confirm"} {
		e.expect("local auth off: "+p, e.post("/api/v2/auth/local/"+p, "", `{}`), 403, featureOff)
	}
	if lt := readFile(t, logPath); strings.Contains(lt, "ADDED local") || strings.Contains(lt, "LOCAL AUTH") {
		t.Errorf("local auth off but logged:\n%s", lt)
	}
	if got := e.scalar("SELECT COUNT(*) FROM pastefy_users"); got != "0" {
		t.Errorf("admin created with local auth off: %s users", got)
	}

	logPath = e.start("PASTEFY_LOCAL_REGISTRATION=false", "PASTEFY_LOCAL_ADMIN_PASSWORD=whatever-1")
	if lt := readFile(t, logPath); !regexp.MustCompile(`ADDED local as auth provider\n`).MatchString(lt) {
		t.Errorf("expected the plain ADDED line:\n%s", lt)
	}
	e.expect("registration off", e.post("/api/v2/auth/local/register", "", `{"username":"dave1","email":"d@example.com","password":"x"}`), 403, featureOff)
	e.expect("login still on", e.login("admin", "whatever-1", false), 200, okKey)
	for _, p := range []string{"request", "verify", "confirm"} {
		e.expect("no SMTP: reset "+p, e.post("/api/v2/auth/local/password-reset/"+p, "", `{"email":"a@b.cd"}`), 403, featureOff)
	}
}

// Port of tests/admin_bootstrap_test.sh.
func TestE2EAdminBootstrap(t *testing.T) {
	e := newE2E(t)

	// A: PASTEFY_LOCAL_ADMIN_PASSWORD set
	e.fresh()
	secret := filepath.Join(e.dir, "secrets-a", "admin-pw")
	fileEnv := "PASTEFY_LOCAL_ADMIN_PASSWORD_FILE=" + secret
	logPath := e.start(fileEnv, "PASTEFY_LOCAL_ADMIN_PASSWORD=Env-Admin-Pass-1")
	if got := e.scalar("SELECT type FROM pastefy_users WHERE auth_provider = 'LOCAL' AND auth_id = 'admin'"); got != "ADMIN" {
		t.Errorf("A: admin type %q", got)
	}
	if _, err := os.Stat(secret); err == nil {
		t.Error("A: password file written")
	}
	if strings.Contains(readFile(t, logPath), "Env-Admin-Pass-1") {
		t.Error("A: password in log")
	}
	r := e.login("admin", "Env-Admin-Pass-1", false)
	if _, has := r.JSON["password_change_required"]; has || r.Status != 200 {
		t.Errorf("A: login %d %s", r.Status, r.Body)
	}
	e.start(fileEnv, "PASTEFY_LOCAL_ADMIN_PASSWORD=Different-Value-2")
	if e.login("admin", "Env-Admin-Pass-1", false).Status != 200 {
		t.Error("A: env var overwrote the password on restart")
	}

	// B: variable unset -> owner-only file
	e.fresh()
	secret = filepath.Join(e.dir, "secrets-b", "admin-pw")
	fileEnv = "PASTEFY_LOCAL_ADMIN_PASSWORD_FILE=" + secret
	logPath = e.start(fileEnv)
	st, err := os.Stat(secret)
	if err != nil {
		t.Fatalf("B: no password file: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("B: file mode %o", st.Mode().Perm())
	}
	pw := strings.TrimSpace(readFile(t, secret))
	logText := readFile(t, logPath)
	wantLine := "LOCAL AUTH: created local admin account 'admin'. Its initial password is in " + secret +
		" (readable by the file owner only). Change it in Settings > Account, or run: pastefy admin set-password. The file is deleted when the password is changed."
	if strings.Count(logText, secret) != 1 || !strings.Contains(logText, wantLine) {
		t.Errorf("B: log:\n%s", logText)
	}
	if len(pw) != 24 || strings.Contains(logText, pw) {
		t.Errorf("B: password length %d or in log", len(pw))
	}
	k := e.login("admin", pw, false).str("key")
	k2 := e.login("admin", pw, false).str("key")
	e.expect("B: change in web", e.post("/api/v2/auth/local/password", k, js(map[string]any{"current_password": pw, "new_password": "web-changed"})), 200, okEmpty)
	if _, err := os.Stat(secret); err == nil {
		t.Error("B: file not deleted after the change")
	}
	if e.signedIn(k2) || !e.signedIn(k) {
		t.Error("B: sessions after change")
	}

	// C: CLI set-password
	e.fresh()
	secret = filepath.Join(e.dir, "secrets-c", "admin-pw")
	fileEnv = "PASTEFY_LOCAL_ADMIN_PASSWORD_FILE=" + secret
	e.start(fileEnv)
	pw = strings.TrimSpace(readFile(t, secret))
	k = e.login("admin", pw, false).str("key")
	out, code := e.cli("cli-new-pass\n", []string{fileEnv}, "admin", "set-password", "--stdin")
	if code != 0 || !strings.Contains(out, "Password set for 'admin'. Its other sessions were signed out.") || strings.Contains(out, "cli-new-pass") {
		t.Errorf("C: CLI %d %q", code, out)
	}
	if _, err := os.Stat(secret); err == nil {
		t.Error("C: CLI didn't delete the file")
	}
	if e.signedIn(k) {
		t.Error("C: CLI didn't sign out sessions")
	}
	e.expect("C: new password", e.login("admin", "cli-new-pass", false), 200, okKey)
	e.expect("C: old password", e.login("admin", pw, false), 401, badLogin)
	out, code = e.cli("", []string{fileEnv}, "admin", "set-password")
	if code != 2 || out != "No terminal available. Run with -it (docker exec -it ...) or pass --stdin.\n" {
		t.Errorf("C: no terminal: %d %q", code, out)
	}
	out, code = e.cli("x\n", []string{fileEnv}, "admin", "set-password", "--stdin", "-u", "Nobody")
	if code != 1 || out != "No local account named 'nobody'.\n" {
		t.Errorf("C: unknown user: %d %q", code, out)
	}
	e.exec("DELETE FROM pastefy_users WHERE auth_provider = 'LOCAL' AND auth_id = 'admin'")
	out, code = e.cli("made-by-cli\n", []string{fileEnv}, "admin", "set-password", "--stdin")
	if code != 0 || out != "Created local admin account 'admin'.\nPassword set for 'admin'. Its other sessions were signed out.\n" {
		t.Errorf("C: create admin: %d %q", code, out)
	}
	e.expect("C: created admin signs in", e.login("admin", "made-by-cli", false), 200, okKey)

	// Usage and argument errors, compared with the Java server's picocli output
	out, code = e.cli("", nil, "admin")
	if code != 0 || !strings.HasPrefix(out, "Usage: admin [-hV] [COMMAND]\nManage local accounts\n") {
		t.Errorf("admin usage: %d %q", code, out)
	}
	out, code = e.cli("", nil, "admin", "bogus")
	if code != 2 || !strings.HasPrefix(out, "Unmatched argument at index 1: 'bogus'\nUsage: pastefy admin [-hV] [COMMAND]\n") {
		t.Errorf("admin bogus: %d %q", code, out)
	}
	out, code = e.cli("", nil, "admin", "set-password", "-u")
	if code != 2 || !strings.HasPrefix(out, "Missing required parameter for option '--username' (<username>)\nUsage: pastefy admin set-password") {
		t.Errorf("set-password -u: %d %q", code, out)
	}
	out, code = e.cli("\n", nil, "admin", "set-password", "--stdin")
	if code != 1 || out != "Enter a password. Nothing was changed.\n" {
		t.Errorf("empty password: %d %q", code, out)
	}
	out, code = e.cli("x\n", nil, "admin", "set-password", "--stdin", "--username=a b")
	if code != 2 || out != "Invalid username: a b\n" {
		t.Errorf("invalid username: %d %q", code, out)
	}
}

// Port of tests/admin_pw_limit_test.sh.
func TestE2EAdminPasswordLimit(t *testing.T) {
	e := newE2E(t)
	p257 := "LongSecret-" + strings.Repeat("x", 246)
	p256 := p257[:256]
	admins := func() string {
		return e.scalar("SELECT COUNT(*) FROM pastefy_users WHERE auth_provider = 'LOCAL' AND auth_id = 'admin'")
	}

	e.fresh()
	secret := filepath.Join(e.dir, "admin-pw")
	fileEnv := "PASTEFY_LOCAL_ADMIN_PASSWORD_FILE=" + secret
	logPath := e.start(fileEnv, "PASTEFY_LOCAL_ADMIN_PASSWORD="+p257)
	logText := readFile(t, logPath)
	if admins() != "0" {
		t.Error("257: admin created")
	}
	if _, err := os.Stat(secret); err == nil {
		t.Error("257: password file written instead")
	}
	if strings.Count(logText, "PASTEFY_LOCAL_ADMIN_PASSWORD can't be used (Password must be at most 256 characters)") != 1 {
		t.Errorf("257: error not logged:\n%s", logText)
	}
	if strings.Contains(logText, "LongSecret") {
		t.Error("257: value in log")
	}

	e.fresh()
	secret = filepath.Join(e.dir, "admin-pw")
	fileEnv = "PASTEFY_LOCAL_ADMIN_PASSWORD_FILE=" + secret
	e.start(fileEnv, "PASTEFY_LOCAL_ADMIN_PASSWORD="+p256)
	if admins() != "1" {
		t.Error("256: admin not created")
	}
	e.expect("256: admin signs in", e.login("admin", p256, false), 200, okKey)
	out, code := e.cli(p257+"\n", []string{fileEnv}, "admin", "set-password", "--stdin")
	if code != 1 || out != "Password must be at most 256 characters. Nothing was changed.\n" {
		t.Errorf("CLI 257: %d %q", code, out)
	}
	if !bytes.Contains([]byte(e.scalar("SELECT password_hash FROM pastefy_users WHERE auth_id = 'admin'")), []byte("$argon2id$")) {
		t.Error("admin hash missing")
	}
}

// mysqlSocket is the server socket for root access (root signs in by socket, without a password).
func mysqlSocket() string {
	if s := os.Getenv("PASTEFY_E2E_MYSQL_SOCKET"); s != "" {
		return s
	}
	return "/run/mysqld/mysqld.sock"
}
