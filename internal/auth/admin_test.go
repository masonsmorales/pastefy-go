package auth

// The bootstrap admin account (EnsureDefaultAdmin, the owner-only password file) and the
// "pastefy admin set-password" command.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

var generatedPassword = regexp.MustCompile(`^[` + passwordAlphabet + `]{24}\n$`)

// checkOwnerOnly fails unless the file exists with mode 0600 and returns its content.
func checkOwnerOnly(t *testing.T, file string) string {
	t.Helper()
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("password file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("password file mode %o, want 600", perm)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fileExists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

func TestEnsureDefaultAdmin(t *testing.T) {
	cases := []struct {
		name         string
		username     string
		password     string
		wantName     string // "" when no account may be created
		wantFile     bool
		wantLog      string
		wantPassword string // the password that must work, when not generated
	}{
		{"password from the environment", "admin", "env-admin-password", "admin", false,
			"created local admin account 'admin' with the password from PASTEFY_LOCAL_ADMIN_PASSWORD", "env-admin-password"},
		{"256-character password", "admin", strings.Repeat("a", 256), "admin", false, "PASTEFY_LOCAL_ADMIN_PASSWORD", strings.Repeat("a", 256)},
		{"257-character password", "admin", strings.Repeat("a", 257), "", false,
			"PASTEFY_LOCAL_ADMIN_PASSWORD can't be used (Password must be at most 256 characters). Admin account not created.", ""},
		{"129 emoji are 258 UTF-16 units", "admin", strings.Repeat("😀", 129), "", false, "can't be used (Password must be at most 256 characters)", ""},
		{"no password: generated file", "admin", "", "admin", true, "(readable by the file owner only)", ""},
		{"blank password: generated file", "admin", "  \t", "admin", true, "Its initial password is in", ""},
		{"custom username is normalized", "  Root ", "env-admin-password", "root", false, "created local admin account 'root'", "env-admin-password"},
		{"blank username means admin", " ", "", "admin", true, "created local admin account 'admin'", ""},
		{"invalid username", "x", "env-admin-password", "", false, "invalid PASTEFY_LOCAL_ADMIN_USERNAME, admin account not created", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			file := filepath.Join(t.TempDir(), "secrets", "admin-initial-password")
			logs := captureLog(t)
			e.local.EnsureDefaultAdmin(tc.username, tc.password, file)

			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("log %q doesn't contain %q", logs.String(), tc.wantLog)
			}
			if strings.TrimSpace(tc.password) != "" && strings.Contains(logs.String(), tc.password) {
				t.Error("the configured password was written to the log")
			}
			if fileExists(file) != tc.wantFile {
				t.Errorf("password file exists = %v, want %v", fileExists(file), tc.wantFile)
			}
			users := e.a.Store.Users("WHERE `auth_provider` = ?", "LOCAL")
			if tc.wantName == "" {
				if len(users) != 0 {
					t.Errorf("account created: %s", store.Deref(users[0].AuthID))
				}
				return
			}
			u := e.local.FindLocalUser(tc.wantName)
			if u == nil {
				t.Fatalf("no account %q", tc.wantName)
			}
			if store.Deref(u.Type) != store.UserTypeAdmin {
				t.Errorf("type %q, want ADMIN", store.Deref(u.Type))
			}
			if u.Email != nil {
				t.Errorf("admin has email %q", *u.Email)
			}
			password := tc.wantPassword
			if tc.wantFile {
				content := checkOwnerOnly(t, file)
				if !generatedPassword.MatchString(content) {
					t.Fatal("password file doesn't hold one 24-character generated password")
				}
				password = strings.TrimSuffix(content, "\n")
				if strings.Contains(logs.String(), password) {
					t.Error("the generated password was written to the log")
				}
				if !strings.Contains(logs.String(), file) {
					t.Error("the log doesn't name the password file")
				}
			}
			if !VerifyPassword(password, u.PasswordHash) {
				t.Error("the admin's password doesn't work")
			}
		})
	}
}

func TestEnsureDefaultAdminExistingAccount(t *testing.T) {
	e := newEnv(t, nil)
	e.user("admin", "existing-password", store.UserTypeUser)
	file := filepath.Join(t.TempDir(), "pw")
	e.local.EnsureDefaultAdmin("admin", "", file)
	e.local.EnsureDefaultAdmin("admin", "other-password", file)
	if fileExists(file) {
		t.Error("password file written although the account exists")
	}
	u := e.local.FindLocalUser("admin")
	if !VerifyPassword("existing-password", u.PasswordHash) || store.Deref(u.Type) != store.UserTypeUser {
		t.Error("existing account changed")
	}
}

func TestEnsureDefaultAdminRunsOnce(t *testing.T) {
	e := newEnv(t, nil)
	file := filepath.Join(t.TempDir(), "pw")
	e.local.EnsureDefaultAdmin("admin", "", file)
	first := checkOwnerOnly(t, file)
	e.local.EnsureDefaultAdmin("admin", "", file)
	if checkOwnerOnly(t, file) != first {
		t.Error("password file rewritten on the second start")
	}
	if n := len(e.a.Store.Users("WHERE `auth_id` = ?", "admin")); n != 1 {
		t.Errorf("%d admin accounts", n)
	}
}

func TestEnsureDefaultAdminUnwritableFile(t *testing.T) {
	e := newEnv(t, nil)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	e.local.EnsureDefaultAdmin("admin", "", filepath.Join(notADir, "pw"))
	if !strings.Contains(logs.String(), "could not write the admin password file") ||
		!strings.Contains(logs.String(), "Admin account not created") {
		t.Errorf("log %q", logs.String())
	}
	if e.local.FindLocalUser("admin") != nil {
		t.Error("admin created without a password file")
	}
}

func TestEnsureDefaultAdminDefaultFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	e := newEnv(t, nil)
	e.local.EnsureDefaultAdmin("admin", "", "  ")
	checkOwnerOnly(t, filepath.Join(dir, DefaultAdminPasswordFile))

	// The file is deleted from the same place when the password changes, also with the setting blank
	e.a.Cfg.Set("pastefy.localauth.admin.passwordfile", "")
	if err := e.local.SetPassword(e.local.FindLocalUser("admin"), "a-new-password", 0); err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(dir, DefaultAdminPasswordFile)) {
		t.Error("default password file not deleted")
	}
}

func TestWriteOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	t.Run("creates parent directories", func(t *testing.T) {
		file := filepath.Join(dir, "a", "b", "secret")
		if err := writeOwnerOnly(file, "one\n"); err != nil {
			t.Fatal(err)
		}
		if got := checkOwnerOnly(t, file); got != "one\n" {
			t.Errorf("content %q", got)
		}
	})
	t.Run("replaces a world-readable file", func(t *testing.T) {
		file := filepath.Join(dir, "existing")
		if err := os.WriteFile(file, []byte("old content that is longer"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeOwnerOnly(file, "new\n"); err != nil {
			t.Fatal(err)
		}
		if got := checkOwnerOnly(t, file); got != "new\n" {
			t.Errorf("content %q", got)
		}
	})
	t.Run("parent is a file", func(t *testing.T) {
		parent := filepath.Join(dir, "plain")
		os.WriteFile(parent, nil, 0o600)
		if err := writeOwnerOnly(filepath.Join(parent, "x"), "y"); err == nil {
			t.Error("no error")
		}
	})
	t.Run("path is a directory with content", func(t *testing.T) {
		d := filepath.Join(dir, "full")
		os.MkdirAll(filepath.Join(d, "child"), 0o700)
		if err := writeOwnerOnly(d, "y"); err == nil {
			t.Error("no error")
		}
	})
}

func TestIOErrorName(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{fs.ErrPermission, "AccessDeniedException"},
		{&fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist}, "NoSuchFileException"},
		{fs.ErrExist, "FileAlreadyExistsException"},
		{errors.New("disk full"), "IOException"},
	}
	for _, tc := range cases {
		if got := ioErrorName(tc.err); got != tc.want {
			t.Errorf("ioErrorName(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestAdminPasswordFileDeletedOnPasswordChange(t *testing.T) {
	file := filepath.Join(t.TempDir(), "admin-pw")
	e := newEnv(t, map[string]string{
		"pastefy.localauth.admin.username":     "Root",
		"pastefy.localauth.admin.passwordfile": file,
	})
	e.local.EnsureDefaultAdmin("root", "", file)
	initial := strings.TrimSuffix(checkOwnerOnly(t, file), "\n")
	admin := e.local.FindLocalUser("root")

	// Another account's change leaves the file alone
	other := e.user("alice", "alice-password", store.UserTypeUser)
	if err := e.local.SetPassword(other, "alice-new-password", 0); err != nil {
		t.Fatal(err)
	}
	if !fileExists(file) {
		t.Fatal("file deleted by another account's password change")
	}
	// A non-local account with the admin's auth id doesn't count either
	oauth := &store.User{ID: "oauth001", Name: store.Ptr("root"), UniqueName: store.Ptr("root2"), AuthID: store.Ptr("root"),
		AuthProvider: store.Ptr("GITHUB"), Type: store.Ptr(store.UserTypeUser)}
	if err := e.a.Store.SaveUser(oauth); err != nil {
		t.Fatal(err)
	}
	e.local.deleteAdminPasswordFileIfAdmin(oauth)
	if !fileExists(file) {
		t.Fatal("file deleted for a non-local account")
	}

	// The admin changing the password in Settings deletes it
	session := e.session(admin, false)
	logs := captureLog(t)
	r := e.post("/api/v2/auth/local/password", session, js(map[string]any{"current_password": initial, "new_password": "root-new-password"}))
	expectResp(t, "change", r, 200, "")
	if fileExists(file) {
		t.Error("initial password file not deleted after the admin's password change")
	}
	if !strings.Contains(logs.String(), "admin password changed; deleted "+file) {
		t.Errorf("log %q", logs.String())
	}
	if strings.Contains(logs.String(), "root-new-password") || strings.Contains(logs.String(), initial) {
		t.Error("a password was written to the log")
	}
}

func TestRegisterBootstrapsAdmin(t *testing.T) {
	cases := []struct {
		name      string
		settings  map[string]string
		wantAdmin string
		wantFile  bool
	}{
		{"generated password", nil, "admin", true},
		{"password from settings", map[string]string{"pastefy.localauth.admin.password": "settings-password"}, "admin", false},
		{"custom username", map[string]string{"pastefy.localauth.admin.username": "boss", "pastefy.localauth.admin.password": "settings-password"}, "boss", false},
		{"password over 256 characters", map[string]string{"pastefy.localauth.admin.password": strings.Repeat("z", 257)}, "", false},
		{"local auth off", map[string]string{"pastefy.localauth": "false"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "pw")
			settings := map[string]string{"pastefy.localauth.admin.passwordfile": file}
			for k, v := range tc.settings {
				settings[k] = v
			}
			a := testapp.New(t, settings)
			a.SetupMiddleware()
			logs := captureLog(t)
			Register(a)
			if _, ok := app.LookupCommand("admin"); !ok {
				t.Error("admin command not registered")
			}
			if a.MailEnabled == nil || a.MailEnabled() {
				t.Error("mail must be registered and off without SMTP")
			}
			a.RunBeforeServe()
			l := NewLocal(a)
			admins := a.Store.Users("WHERE `type` = ?", store.UserTypeAdmin)
			if tc.wantAdmin == "" {
				if len(admins) != 0 {
					t.Errorf("admin created")
				}
			} else if u := l.FindLocalUser(tc.wantAdmin); u == nil || store.Deref(u.Type) != store.UserTypeAdmin {
				t.Errorf("admin %q not created", tc.wantAdmin)
			}
			if fileExists(file) != tc.wantFile {
				t.Errorf("file exists = %v, want %v", fileExists(file), tc.wantFile)
			}
			if a.LocalAuthEnabled && !strings.Contains(logs.String(), "ADDED local as auth provider (registration on)") {
				t.Errorf("log %q", logs.String())
			}
			if p := tc.settings["pastefy.localauth.admin.password"]; p != "" && strings.Contains(logs.String(), p) {
				t.Error("password written to the log")
			}
		})
	}
}

func TestRegisterLogsPasswordReset(t *testing.T) {
	a := testapp.New(t, map[string]string{
		"smtp.host": "127.0.0.1", "smtp.from": "p@example.com", "pastefy.localauth.registration": "false",
		"pastefy.localauth.admin.password": "settings-password",
	})
	a.SetupMiddleware()
	logs := captureLog(t)
	Register(a)
	a.RunBeforeServe()
	if !strings.Contains(logs.String(), "ADDED local as auth provider (password reset by email on)") {
		t.Errorf("log %q", logs.String())
	}
}

// ---- pastefy admin set-password ----

type cliResult struct {
	code     int
	out, err string
}

// runCLI runs "pastefy admin <args>" with the given standard input; prompt answers the no-echo prompts (nil: no
// terminal).
func runCLI(l *Local, stdin string, prompt func(string) (string, error), args ...string) cliResult {
	var out, errOut bytes.Buffer
	code := runAdmin(l, args, adminIO{in: strings.NewReader(stdin), out: &out, err: &errOut, readPassword: prompt})
	return cliResult{code, out.String(), errOut.String()}
}

func TestAdminCommandUsage(t *testing.T) {
	e := newEnv(t, nil)
	cases := []struct {
		name    string
		args    []string
		code    int
		out     string // substring of standard output
		errText string // substring of standard error
	}{
		{"no arguments", nil, 0, "Usage: admin [-hV] [COMMAND]", ""},
		{"--help", []string{"--help"}, 0, "Usage: pastefy admin [-hV] [COMMAND]", ""},
		{"-h", []string{"-h"}, 0, "set-password  Set a local account's password", ""},
		{"-V", []string{"-V"}, 0, "", ""},
		{"unknown option", []string{"-x"}, 2, "", "Unknown option: '-x'"},
		{"unknown command", []string{"frobnicate"}, 2, "", "Unmatched argument at index 1: 'frobnicate'"},
		{"set-password --help", []string{"set-password", "--help"}, 0, "Usage: pastefy admin set-password [-hV] [--stdin] [-u=<username>]", ""},
		{"set-password -V", []string{"set-password", "-V"}, 0, "", ""},
		{"set-password missing username value", []string{"set-password", "--username"}, 2, "", "Missing required parameter for option '--username' (<username>)"},
		{"set-password unknown option", []string{"set-password", "--force"}, 2, "", "Unknown option: '--force'"},
		{"set-password extra argument", []string{"set-password", "--stdin", "extra"}, 2, "", "Unmatched argument at index 3: 'extra'"},
		{"set-password invalid username", []string{"set-password", "--stdin", "-u", "A B"}, 2, "", "Invalid username: a b"},
		{"set-password without a terminal", []string{"set-password"}, 2, "", "No terminal available. Run with -it (docker exec -it ...) or pass --stdin."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := runCLI(e.local, "some-password\n", nil, tc.args...)
			if r.code != tc.code {
				t.Errorf("exit code %d, want %d (out %q, err %q)", r.code, tc.code, r.out, r.err)
			}
			if !strings.Contains(r.out, tc.out) || !strings.Contains(r.err, tc.errText) {
				t.Errorf("out %q, err %q; want %q / %q", r.out, r.err, tc.out, tc.errText)
			}
			if tc.code == 2 && tc.errText != "" && !strings.Contains(r.err, "Usage:") && !strings.Contains(r.err, "Invalid username") && !strings.Contains(r.err, "No terminal") {
				t.Errorf("usage not printed on error: %q", r.err)
			}
		})
	}
	if e.local.FindLocalUser("admin") != nil {
		t.Error("usage errors created an account")
	}
}

func TestAdminCommandEntryPoint(t *testing.T) {
	e := newEnv(t, nil)
	cmd := adminCommand()
	if cmd.Name != "admin" || cmd.Description != "Manage local accounts" {
		t.Errorf("command %+v", cmd)
	}
	// -V prints nothing and touches nothing
	if code := cmd.Run(e.a, []string{"-V"}); code != 0 {
		t.Errorf("exit code %d", code)
	}
	if cio := osAdminIO(); cio.in != os.Stdin || cio.out != os.Stdout || cio.err != os.Stderr {
		t.Error("osAdminIO doesn't use the standard streams")
	}
}

func TestAdminSetPasswordCreatesAdmin(t *testing.T) {
	cases := []struct {
		name     string
		settings map[string]string
		args     []string
		admin    string
	}{
		{"default admin", nil, []string{"set-password", "--stdin"}, "admin"},
		{"configured admin username", map[string]string{"pastefy.localauth.admin.username": "Root"}, []string{"set-password", "--stdin"}, "root"},
		{"admin named explicitly", nil, []string{"set-password", "--stdin", "--username", "ADMIN"}, "admin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.settings)
			const pw = "cli-admin-password"
			r := runCLI(e.local, pw+"\nignored second line\n", nil, tc.args...)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.err)
			}
			want := "Created local admin account '" + tc.admin + "'.\nPassword set for '" + tc.admin + "'. Its other sessions were signed out.\n"
			if r.out != want {
				t.Errorf("out %q, want %q", r.out, want)
			}
			if strings.Contains(r.out+r.err, pw) {
				t.Error("password printed")
			}
			u := e.local.FindLocalUser(tc.admin)
			if u == nil || store.Deref(u.Type) != store.UserTypeAdmin {
				t.Fatal("admin account not created")
			}
			if !VerifyPassword(pw, u.PasswordHash) {
				t.Error("password not set")
			}
		})
	}
}

func TestAdminSetPasswordExistingAccount(t *testing.T) {
	e := newEnv(t, nil)
	alice := e.user("alice", "alice-old-password", store.UserTypeUser)
	bob := e.user("bob", "bob-password", store.UserTypeUser)
	usernameForms := [][]string{
		{"--username", "alice"},
		{"--username=alice"},
		{"-u", "Alice"},
		{"-ualice"},
		{"-u=alice"},
	}
	for i, form := range usernameForms {
		t.Run(strings.Join(form, " "), func(t *testing.T) {
			s1, s2 := e.session(alice, false), e.session(alice, true)
			api := e.apiKey(alice)
			bobSession := e.session(bob, false)
			pw := "alice-cli-password-" + string(rune('a'+i))
			r := runCLI(e.local, pw+"\r\n", nil, append([]string{"set-password", "--stdin"}, form...)...)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.err)
			}
			if r.out != "Password set for 'alice'. Its other sessions were signed out.\n" {
				t.Errorf("out %q", r.out)
			}
			if !VerifyPassword(pw, e.local.FindLocalUser("alice").PasswordHash) {
				t.Error("password not set")
			}
			if e.keyExists(s1) || e.keyExists(s2) {
				t.Error("a browser session survived set-password")
			}
			if !e.keyExists(api) {
				t.Error("API key deleted by set-password")
			}
			if !e.keyExists(bobSession) {
				t.Error("another account's session was deleted")
			}
			if store.Deref(e.local.FindLocalUser("alice").Type) != store.UserTypeUser {
				t.Error("account type changed")
			}
		})
	}
}

func TestAdminSetPasswordRefusals(t *testing.T) {
	e := newEnv(t, nil)
	e.user("alice", "alice-old-password", store.UserTypeUser)
	cases := []struct {
		name    string
		stdin   string
		args    []string
		code    int
		errText string
	}{
		{"257 characters", strings.Repeat("p", 257) + "\n", []string{"--username", "alice"}, 1, "Password must be at most 256 characters. Nothing was changed."},
		{"257 characters for a new admin", strings.Repeat("p", 257) + "\n", nil, 1, "Password must be at most 256 characters. Nothing was changed."},
		{"empty input", "", nil, 1, "Enter a password. Nothing was changed."},
		{"empty line", "\n", []string{"-u", "alice"}, 1, "Enter a password. Nothing was changed."},
		{"unknown account", "some-password\n", []string{"-u", "bob"}, 1, "No local account named 'bob'."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := runCLI(e.local, tc.stdin, nil, append([]string{"set-password", "--stdin"}, tc.args...)...)
			if r.code != tc.code || !strings.Contains(r.err, tc.errText) {
				t.Errorf("exit %d, err %q; want %d, %q", r.code, r.err, tc.code, tc.errText)
			}
			if r.out != "" {
				t.Errorf("out %q", r.out)
			}
		})
	}
	if !VerifyPassword("alice-old-password", e.local.FindLocalUser("alice").PasswordHash) {
		t.Error("password changed by a refused command")
	}
	if e.local.FindLocalUser("admin") != nil || e.local.FindLocalUser("bob") != nil {
		t.Error("account created by a refused command")
	}

	// Exactly 256 characters is accepted
	long := strings.Repeat("p", 256)
	if r := runCLI(e.local, long+"\n", nil, "set-password", "--stdin", "-u", "alice"); r.code != 0 {
		t.Fatalf("256 characters refused: %s", r.err)
	}
	if !VerifyPassword(long, e.local.FindLocalUser("alice").PasswordHash) {
		t.Error("256-character password not set")
	}
}

func TestAdminSetPasswordPrompt(t *testing.T) {
	cases := []struct {
		name    string
		answers []string
		failOn  int // 1-based prompt that returns an error, 0 for none
		code    int
		errText string
	}{
		{"matching passwords", []string{"prompt-password", "prompt-password"}, 0, 0, ""},
		{"different passwords", []string{"prompt-password", "prompt-passwort"}, 0, 1, "The passwords don't match. Nothing was changed."},
		{"read error", []string{"prompt-password", "prompt-password"}, 2, 1, "The passwords don't match. Nothing was changed."},
		{"257 characters", []string{strings.Repeat("q", 257), strings.Repeat("q", 257)}, 0, 1, "Password must be at most 256 characters. Nothing was changed."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			var prompts []string
			prompt := func(p string) (string, error) {
				prompts = append(prompts, p)
				if len(prompts) == tc.failOn {
					return "", errors.New("read failed")
				}
				return tc.answers[len(prompts)-1], nil
			}
			r := runCLI(e.local, "stdin-is-ignored\n", prompt, "set-password")
			if r.code != tc.code || !strings.Contains(r.err, tc.errText) {
				t.Fatalf("exit %d, err %q; want %d, %q", r.code, r.err, tc.code, tc.errText)
			}
			if len(prompts) != 2 || prompts[0] != "New password for 'admin': " || prompts[1] != "Repeat the password: " {
				t.Errorf("prompts %q", prompts)
			}
			if strings.Contains(r.out+r.err, tc.answers[0]) {
				t.Error("password printed")
			}
			u := e.local.FindLocalUser("admin")
			if tc.code != 0 {
				if u != nil {
					t.Error("admin created")
				}
				return
			}
			if u == nil || !VerifyPassword(tc.answers[0], u.PasswordHash) {
				t.Error("admin not created with the prompted password")
			}
			if VerifyPassword("stdin-is-ignored", u.PasswordHash) {
				t.Error("standard input used without --stdin")
			}
		})
	}
}

func TestAdminSetPasswordDeletesInitialPasswordFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "admin-initial-password")
	e := newEnv(t, map[string]string{"pastefy.localauth.admin.passwordfile": file})
	e.local.EnsureDefaultAdmin("admin", "", file)
	admin := e.local.FindLocalUser("admin")
	session := e.session(admin, true)
	if !fileExists(file) {
		t.Fatal("no initial password file")
	}
	r := runCLI(e.local, "admin-cli-password\n", nil, "set-password", "--stdin")
	if r.code != 0 || strings.Contains(r.out, "Created") {
		t.Fatalf("exit %d, out %q, err %q", r.code, r.out, r.err)
	}
	if fileExists(file) {
		t.Error("initial password file not deleted by set-password")
	}
	if e.keyExists(session) {
		t.Error("admin session survived set-password")
	}
	if !VerifyPassword("admin-cli-password", e.local.FindLocalUser("admin").PasswordHash) {
		t.Error("password not set")
	}
}

func TestCreateLocalUserUniqueNames(t *testing.T) {
	e := newEnv(t, nil)
	testapp.User(t, e.a, "taken001", "ab")
	cases := []struct {
		username, wantUnique string
	}{
		{"a.b", "ab1"}, // "ab" belongs to someone else
		{"a-b", "ab2"},
		{"a_b_c", "abc"},
		{strings.Repeat("x", 32), strings.Repeat("x", 28)},
		{strings.Repeat("x", 30), strings.Repeat("x", 28) + "1"},
	}
	for _, tc := range cases {
		u, err := e.local.CreateLocalUser(tc.username, nil, "pw", store.UserTypeUser)
		if err != nil {
			t.Fatal(err)
		}
		if got := store.Deref(u.UniqueName); got != tc.wantUnique {
			t.Errorf("%s: unique name %q, want %q", tc.username, got, tc.wantUnique)
		}
		if store.Deref(u.AuthID) != tc.username || store.Deref(u.Name) != tc.username || !u.IsLocal() {
			t.Errorf("%s: account %+v", tc.username, u)
		}
		if u.ID == "" || e.local.FindLocalUser(tc.username) == nil {
			t.Errorf("%s: not saved", tc.username)
		}
	}
	if e.local.FindLocalUser("ab1") != nil {
		t.Error("FindLocalUser found an account by its unique name")
	}
	if e.local.FindLocalUserByEmail("ab@example.com") == nil {
		t.Error("FindLocalUserByEmail missed a local account")
	}
	if e.local.FindLocalUserByEmail("AB@example.com") != nil {
		t.Error("FindLocalUserByEmail expects a normalized address")
	}
}
