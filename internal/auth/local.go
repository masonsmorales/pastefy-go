package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// Local account rules, as in the Java server's LocalAuth.
const (
	// MaxPasswordLength is the only password rule for now: an upper bound so a single request can't be made
	// arbitrarily expensive. It counts UTF-16 code units, as Java's String.length() does (an emoji counts as 2).
	MaxPasswordLength = 256
	// ResetCodeTTL is how long a password reset code works.
	ResetCodeTTL = 15 * time.Minute
	// ResetCodeMaxAttempts is how many wrong guesses delete a reset code.
	ResetCodeMaxAttempts = 5
	// DefaultAdminUsername is the bootstrap admin's username unless PASTEFY_LOCAL_ADMIN_USERNAME is set.
	DefaultAdminUsername = "admin"
	// DefaultAdminPasswordFile is where a generated admin password goes unless PASTEFY_LOCAL_ADMIN_PASSWORD_FILE is
	// set.
	DefaultAdminPasswordFile = "admin-initial-password"

	providerLocal    = "LOCAL"
	passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	codeAlphabet     = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,31}$`)
	// Java's \s (without UNICODE_CHARACTER_CLASS) is [ \t\n\x0B\f\r]; Go's \s lacks \x0B, so the class is spelled out.
	emailPattern = regexp.MustCompile(`^[^ \t\n\x0B\f\r@"<>,;:()\[\]\\]{1,64}@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`)
	codeStrip    = regexp.MustCompile(`[ \t\n\x0B\f\r-]`)

	// Full Unicode case mapping, like Java's toLowerCase/toUpperCase(Locale.ROOT) (for example İ -> i̇, ß -> SS).
	lowerCaser = cases.Lower(language.Und)
	upperCaser = cases.Upper(language.Und)
)

// javaLength is Java's String.length(): the number of UTF-16 code units.
func javaLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// javaTrim is Java's String.trim(): it removes characters up to U+0020 from both ends.
func javaTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
}

// NormalizeUsername trims and lower-cases a username.
func NormalizeUsername(username string) string {
	return lowerCaser.String(javaTrim(username))
}

// NormalizeEmail trims and lower-cases an email address.
func NormalizeEmail(email string) string {
	return lowerCaser.String(javaTrim(email))
}

// MaxSignInUsernameLength is the longest username a sign-in attempt is looked up and counted under.
const MaxSignInUsernameLength = 64

// IsValidUsername checks a normalized username: 3 to 32 characters, letters, numbers, dots, dashes and underscores,
// starting with a letter or number.
func IsValidUsername(username string) bool {
	return usernamePattern.MatchString(username)
}

// IsValidEmail checks a normalized email address.
func IsValidEmail(email string) bool {
	return javaLength(email) <= 254 && emailPattern.MatchString(email)
}

// ValidateNewPassword returns an error message, or "" when the password is acceptable.
func ValidateNewPassword(password string) string {
	if password == "" {
		return "Enter a password"
	}
	if javaLength(password) > MaxPasswordLength {
		return fmt.Sprintf("Password must be at most %d characters", MaxPasswordLength)
	}
	return ""
}

// Local holds the local-account state that lives in memory: the attempt limiters.
type Local struct {
	a *app.App

	IPLimiter           *Limiter
	UserLimiter         *Limiter
	RegistrationLimiter *Limiter
	ResetIPLimiter      *Limiter
	ResetEmailLimiter   *Limiter
}

// NewLocal returns the local-account service with the Java server's limits.
func NewLocal(a *app.App) *Local {
	return &Local{
		a:                   a,
		IPLimiter:           NewLimiter(20, 15*time.Minute),
		UserLimiter:         NewLimiter(10, 15*time.Minute),
		RegistrationLimiter: NewLimiter(10, time.Hour),
		ResetIPLimiter:      NewLimiter(10, time.Hour),
		ResetEmailLimiter:   NewLimiter(3, time.Hour),
	}
}

// FindLocalUser returns the local account with the username, or nil.
func (l *Local) FindLocalUser(username string) *store.User {
	return l.first("WHERE `auth_provider` = ? AND `auth_id` = ? LIMIT 1", providerLocal, username)
}

// FindLocalUserByEmail returns the local account with the email address, or nil.
func (l *Local) FindLocalUserByEmail(email string) *store.User {
	return l.first("WHERE `auth_provider` = ? AND `email` = ? LIMIT 1", providerLocal, email)
}

func (l *Local) first(where string, args ...any) *store.User {
	if users := l.a.Store.Users(where, args...); len(users) > 0 {
		return users[0]
	}
	return nil
}

var nonAlphaNum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// CreateLocalUser creates a local account. The caller has validated the username, email and password and checked
// that they are free. email may be nil (the bootstrap admin has none).
func (l *Local) CreateLocalUser(username string, email *string, password, userType string) (*store.User, error) {
	u := l.a.Store.NewUser()
	u.AuthProvider = store.Ptr(providerLocal)
	u.AuthID = store.Ptr(username)
	u.Name = store.Ptr(username)
	u.Email = email
	unique := nonAlphaNum.ReplaceAllString(username, "")
	if unique == "" {
		unique = "user"
	}
	if len(unique) > 28 {
		unique = unique[:28]
	}
	name := unique
	for i := 1; l.a.Store.UserByName(name) != nil; i++ {
		name = fmt.Sprintf("%s%d", unique, i)
	}
	u.UniqueName = store.Ptr(name)
	u.Type = store.Ptr(userType)
	u.PasswordHash = store.Ptr(HashPassword(password))
	if err := l.a.Store.SaveUser(u); err != nil {
		return nil, err
	}
	return u, nil
}

// SetPassword sets a new password and signs out the user's browser sessions, except keepAuthKeyID when it isn't 0.
// API keys and access tokens stay. If this is the admin account, the generated initial-password file is deleted
// because its password no longer works.
func (l *Local) SetPassword(u *store.User, newPassword string, keepAuthKeyID int) error {
	u.PasswordHash = store.Ptr(HashPassword(newPassword))
	if err := l.a.Store.SaveUser(u); err != nil {
		return err
	}
	l.deleteAdminPasswordFileIfAdmin(u)
	q := "DELETE FROM `pastefy_auth_keys` WHERE `user_id` = ? AND `type` = ?"
	args := []any{u.ID, store.AuthKeyUser}
	if keepAuthKeyID != 0 {
		q += " AND `id` != ?"
		args = append(args, keepAuthKeyID)
	}
	_, err := l.a.DB.Exec(q, args...)
	return err
}

// ---- Password reset codes ----

// resetCodeMu makes issuing and checking reset codes one at a time.
var resetCodeMu sync.Mutex

// IssueResetCode creates a new reset code for the user (replacing any earlier one) and returns it in display form,
// for example ABCD-EF23. Only a SHA-256 hash of the code is stored.
func (l *Local) IssueResetCode(u *store.User) (string, error) {
	// One at a time, so two requests at once (a double click) can't both delete before both insert and leave two codes.
	resetCodeMu.Lock()
	defer resetCodeMu.Unlock()
	if _, err := l.a.DB.Exec("DELETE FROM `pastefy_password_reset_codes` WHERE `user_id` = ?", u.ID); err != nil {
		return "", err
	}
	code := randomFrom(codeAlphabet, 8)
	now := store.Now()
	expires := time.Now().Add(ResetCodeTTL)
	rc := &store.PasswordResetCode{
		UserID:    store.Ptr(u.ID),
		CodeHash:  store.Ptr(hashCode(code)),
		ExpiresAt: &expires,
		Attempts:  store.Ptr(0),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := l.a.DB.Insert("password_reset_codes", rc); err != nil {
		return "", err
	}
	return code[:4] + "-" + code[4:], nil
}

// CheckResetCode checks a reset code. A wrong guess counts against the code; after ResetCodeMaxAttempts wrong guesses,
// or once expired, the code is deleted. With consume, a right code is deleted too.
//
// Checks run one at a time (as Java's synchronized checkResetCode), so parallel guesses can't each read the same
// attempt count and go past the limit, and a right code can't be used by two requests at once.
func (l *Local) CheckResetCode(u *store.User, code *string, consume bool) bool {
	if u == nil || code == nil {
		return false
	}
	resetCodeMu.Lock()
	defer resetCodeMu.Unlock()
	var codes []*store.PasswordResetCode
	if err := l.a.DB.Select(&codes, "SELECT * FROM `pastefy_password_reset_codes` WHERE `user_id` = ? LIMIT 1", u.ID); err != nil || len(codes) == 0 {
		return false
	}
	rc := codes[0]
	attempts := store.Deref(rc.Attempts)
	if rc.ExpiresAt == nil || rc.ExpiresAt.Before(time.Now()) || (rc.Attempts != nil && attempts >= ResetCodeMaxAttempts) {
		l.deleteResetCode(rc)
		return false
	}
	ok := subtle.ConstantTimeCompare([]byte(store.Deref(rc.CodeHash)), []byte(hashCode(normalizeCode(*code)))) == 1
	if !ok {
		attempts++
		if attempts >= ResetCodeMaxAttempts {
			l.deleteResetCode(rc)
		} else {
			rc.Attempts = &attempts
			rc.UpdatedAt = store.Now()
			l.a.DB.Update("password_reset_codes", rc)
		}
		return false
	}
	if consume {
		l.deleteResetCode(rc)
	}
	return true
}

func (l *Local) deleteResetCode(rc *store.PasswordResetCode) {
	l.a.DB.Exec("DELETE FROM `pastefy_password_reset_codes` WHERE `id` = ?", rc.ID)
}

// normalizeCode removes spaces and dashes and upper-cases the code.
func normalizeCode(code string) string {
	return upperCaser.String(codeStrip.ReplaceAllString(code, ""))
}

// hashCode is the hex SHA-256 of the code's US-ASCII bytes (other characters become '?', as in Java).
func hashCode(code string) string {
	b := make([]byte, 0, len(code))
	for _, r := range code {
		if r < 0x80 {
			b = append(b, byte(r))
		} else {
			b = append(b, '?')
		}
	}
	return store.SHA256Hex(b)
}

// randomFrom returns n characters picked at random from alphabet.
func randomFrom(alphabet string, n int) string {
	b := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range b {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		b[i] = alphabet[x.Int64()]
	}
	return string(b)
}

// ---- Bootstrap admin ----

// adminName is the configured admin username, normalized.
func (l *Local) adminName() string {
	return NormalizeUsername(l.a.Cfg.Get("pastefy.localauth.admin.username", DefaultAdminUsername))
}

// EnsureDefaultAdmin creates the local admin account if no local account with that username exists yet (fresh
// installs and databases migrated from upstream Pastefy alike):
//   - PASTEFY_LOCAL_ADMIN_PASSWORD set: that is the admin's password.
//   - Not set: a random password is written to an owner-only (0600) file; only the file's path is logged. The file is
//     deleted once the password is changed in the web interface or with pastefy admin set-password.
//
// Passwords are never written to the log.
func (l *Local) EnsureDefaultAdmin(username, configuredPassword, passwordFile string) {
	if strings.TrimSpace(username) == "" {
		username = DefaultAdminUsername
	}
	name := NormalizeUsername(username)
	if !IsValidUsername(name) {
		log.Println("LOCAL AUTH: invalid PASTEFY_LOCAL_ADMIN_USERNAME, admin account not created")
		return
	}
	if l.FindLocalUser(name) != nil {
		return
	}

	if strings.TrimSpace(configuredPassword) != "" {
		// Same rules as every other password. The value itself is never logged.
		if problem := ValidateNewPassword(configuredPassword); problem != "" {
			log.Println("LOCAL AUTH: PASTEFY_LOCAL_ADMIN_PASSWORD can't be used (" + problem +
				"). Admin account not created. Fix the variable and restart, or run: pastefy admin set-password")
			return
		}
		if _, err := l.CreateLocalUser(name, nil, configuredPassword, store.UserTypeAdmin); err != nil {
			log.Printf("LOCAL AUTH: could not create the local admin account: %v", err)
			return
		}
		log.Println("LOCAL AUTH: created local admin account '" + name + "' with the password from PASTEFY_LOCAL_ADMIN_PASSWORD.")
		return
	}

	generated := randomFrom(passwordAlphabet, 24)
	if strings.TrimSpace(passwordFile) == "" {
		passwordFile = DefaultAdminPasswordFile
	}
	file, err := filepath.Abs(passwordFile)
	if err == nil {
		err = writeOwnerOnly(file, generated+"\n")
	}
	if err != nil {
		log.Println("LOCAL AUTH: could not write the admin password file " + file + " (" + ioErrorName(err) +
			"). Admin account not created. Set PASTEFY_LOCAL_ADMIN_PASSWORD or run: pastefy admin set-password")
		return
	}
	if _, err := l.CreateLocalUser(name, nil, generated, store.UserTypeAdmin); err != nil {
		log.Printf("LOCAL AUTH: could not create the local admin account: %v", err)
		return
	}
	log.Println("LOCAL AUTH: created local admin account '" + name + "'. Its initial password is in " + file +
		" (readable by the file owner only). Change it in Settings > Account, or run: pastefy admin set-password." +
		" The file is deleted when the password is changed.")
}

// writeOwnerOnly writes text to a new file that only its owner can read or write (0600).
func writeOwnerOnly(file, text string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		return err
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ioErrorName names a file error the way the Java server's log did (its exception class name).
func ioErrorName(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "AccessDeniedException"
	case errors.Is(err, fs.ErrNotExist):
		return "NoSuchFileException"
	case errors.Is(err, fs.ErrExist):
		return "FileAlreadyExistsException"
	}
	return "IOException"
}

// deleteAdminPasswordFileIfAdmin deletes the generated admin password file once the admin's password changes.
func (l *Local) deleteAdminPasswordFileIfAdmin(u *store.User) {
	if !u.IsLocal() || store.Deref(u.AuthID) != l.adminName() {
		return
	}
	name := l.a.Cfg.Get("pastefy.localauth.admin.passwordfile", DefaultAdminPasswordFile)
	if strings.TrimSpace(name) == "" {
		// The same file EnsureDefaultAdmin writes when the setting is blank
		name = DefaultAdminPasswordFile
	}
	file, err := filepath.Abs(name)
	if err != nil {
		return
	}
	if err := os.Remove(file); err == nil {
		log.Println("LOCAL AUTH: admin password changed; deleted " + file)
	}
}
