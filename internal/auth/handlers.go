package auth

import (
	"fmt"
	"log"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/mail"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// LocalAuthResponse is the body of every /api/v2/auth/local response.
type LocalAuthResponse struct {
	Success bool    `json:"success"`
	Key     *string `json:"key,omitempty"`
	Message *string `json:"message,omitempty"`
}

// failure sets the status and returns {"success":false,"message":...}.
func failure(c *httpx.Ctx, status int, message string) (any, error) {
	c.Status(status)
	return LocalAuthResponse{Message: &message}, nil
}

// handlers serves the local sign-in routes (LocalAuthController and SessionController in the Java server).
type handlers struct {
	a     *app.App
	local *Local
	mail  *mail.Service
}

func (h *handlers) routes() {
	r := h.a.Router
	r.Post("/api/v2/auth/local/login", h.login, "local-auth-enabled")
	r.Post("/api/v2/auth/local/password", h.changePassword, "local-auth-enabled", "auth")
	r.Post("/api/v2/auth/local/register", h.register, "local-auth-enabled", "local-registration-enabled")
	r.Post("/api/v2/auth/local/password-reset/request", h.requestPasswordReset, "local-auth-enabled", "password-reset-enabled")
	r.Post("/api/v2/auth/local/password-reset/verify", h.verifyPasswordReset, "local-auth-enabled", "password-reset-enabled")
	r.Post("/api/v2/auth/local/password-reset/confirm", h.confirmPasswordReset, "local-auth-enabled", "password-reset-enabled")
	r.Post("/api/v2/auth/logout", h.logout, "auth")
}

// signInUserKey is the sign-in limiter's key for a username: the username and the client address together.
func signInUserKey(username string, c *httpx.Ctx) string {
	return "user:" + username + "@" + httpx.ClientIP(c.R)
}

// startSession creates and saves a browser session key for the user.
func (h *handlers) startSession(u *store.User, remember bool) (*store.AuthKey, error) {
	k := store.NewAuthKey(u.ID, store.AuthKeyUser)
	h.a.Sessions.Start(k, remember)
	if err := h.a.Store.SaveAuthKey(k); err != nil {
		return nil, err
	}
	return k, nil
}

// POST /api/v2/auth/local/login {"username","password","remember"}
func (h *handlers) login(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("username", "password"); err != nil {
		return nil, err
	}
	rawUsername, err := b.required("username")
	if err != nil {
		return nil, err
	}
	password, err := b.required("password")
	if err != nil {
		return nil, err
	}
	remember, err := b.boolean("remember")
	if err != nil {
		return nil, err
	}

	l := h.local
	username := NormalizeUsername(rawUsername)
	ipKey := "ip:" + httpx.ClientIP(c.R)
	if javaLength(username) > MaxSignInUsernameLength {
		// No account has a name this long (local usernames are at most 32 characters). Count the failure against the
		// address only, so huge names never become limiter entries that hold memory.
		if l.IPLimiter.IsBlocked(ipKey) {
			return failure(c, 429, "Too many failed sign-in attempts. Try again in 15 minutes.")
		}
		l.IPLimiter.RecordFailure(ipKey)
		return failure(c, 401, "Invalid username or password")
	}
	// Per account and client address, so wrong passwords from someone else's address can't lock the account. The
	// per-address limit above still caps guesses from any one address.
	userKey := signInUserKey(username, c)

	if l.IPLimiter.IsBlocked(ipKey) || l.UserLimiter.IsBlocked(userKey) {
		return failure(c, 429, "Too many failed sign-in attempts. Try again in 15 minutes.")
	}

	var user *store.User
	if IsValidUsername(username) {
		user = l.FindLocalUser(username)
	}
	var hash *string
	if user != nil {
		hash = user.PasswordHash
	}
	if !VerifyPassword(password, hash) {
		l.IPLimiter.RecordFailure(ipKey)
		l.UserLimiter.RecordFailure(userKey)
		return failure(c, 401, "Invalid username or password")
	}

	if store.Deref(user.Type) == store.UserTypeBlocked {
		return failure(c, 403, "This account is blocked")
	}

	l.UserLimiter.Reset(userKey)

	k, err := h.startSession(user, remember)
	if err != nil {
		return nil, err
	}
	return LocalAuthResponse{Success: true, Key: k.Key}, nil
}

// POST /api/v2/auth/local/password {"current_password","new_password"}
func (h *handlers) changePassword(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("current_password", "new_password"); err != nil {
		return nil, err
	}
	current, err := b.required("current_password")
	if err != nil {
		return nil, err
	}
	newPassword, err := b.required("new_password")
	if err != nil {
		return nil, err
	}

	// Only an interactive session may change the password, not API keys or third-party access tokens
	if c.AuthKey == nil || store.Deref(c.AuthKey.Type) != store.AuthKeyUser {
		return nil, httpx.PermissionsDenied()
	}
	user := c.User
	if !user.IsLocal() {
		return failure(c, 400, "This account signs in with "+store.ProviderName(store.Deref(user.AuthProvider))+" and has no local password")
	}

	l := h.local
	userKey := "user:" + store.Deref(user.AuthID)
	if l.UserLimiter.IsBlocked(userKey) {
		return failure(c, 429, "Too many failed attempts. Try again in 15 minutes.")
	}

	if !VerifyPassword(current, user.PasswordHash) {
		l.UserLimiter.RecordFailure(userKey)
		return failure(c, 400, "Current password is incorrect")
	}

	problem := ValidateNewPassword(newPassword)
	if problem == "" && newPassword == current {
		problem = "New password must be different from the current one"
	}
	if problem != "" {
		return failure(c, 400, problem)
	}

	// Signs out other browser sessions; keeps this one and any API keys
	if err := l.SetPassword(user, newPassword, c.AuthKey.ID); err != nil {
		return nil, err
	}
	return LocalAuthResponse{Success: true}, nil
}

// POST /api/v2/auth/local/register {"username","email","password"}
func (h *handlers) register(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("username", "email", "password"); err != nil {
		return nil, err
	}
	rawUsername, err := b.required("username")
	if err != nil {
		return nil, err
	}
	rawEmail, err := b.required("email")
	if err != nil {
		return nil, err
	}
	password, err := b.required("password")
	if err != nil {
		return nil, err
	}

	l := h.local
	ipKey := "ip:" + httpx.ClientIP(c.R)
	if l.RegistrationLimiter.IsBlocked(ipKey) {
		return failure(c, 429, "Too many registrations from your network. Try again later.")
	}
	l.RegistrationLimiter.RecordFailure(ipKey) // counts every attempt

	username := NormalizeUsername(rawUsername)
	email := NormalizeEmail(rawEmail)

	if !IsValidUsername(username) {
		return failure(c, 400, "Usernames are 3 to 32 characters: letters, numbers, dots, dashes and underscores, starting with a letter or number")
	}
	if !IsValidEmail(email) {
		return failure(c, 400, "Enter a valid email address")
	}
	if problem := ValidateNewPassword(password); problem != "" {
		return failure(c, 400, problem)
	}
	if l.FindLocalUser(username) != nil {
		return failure(c, 409, "That username is taken")
	}
	if l.FindLocalUserByEmail(email) != nil {
		return failure(c, 409, "An account already uses that email. Use \"Forgot password?\" to reset it.")
	}

	userType := store.UserTypeUser
	if strings.EqualFold(h.a.Cfg.Get("pastefy.grantaccessrequired", "false"), "true") {
		userType = store.UserTypeAwaitingAccess
	}
	user, err := l.CreateLocalUser(username, &email, password, userType)
	if err != nil {
		return nil, err
	}

	// A new account starts with a session that ends when the browser closes
	k, err := h.startSession(user, false)
	if err != nil {
		return nil, err
	}
	return LocalAuthResponse{Success: true, Key: k.Key}, nil
}

// POST /api/v2/auth/local/password-reset/request {"email"}
func (h *handlers) requestPasswordReset(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("email"); err != nil {
		return nil, err
	}
	rawEmail, err := b.required("email")
	if err != nil {
		return nil, err
	}
	// The Java mapper read the whole request, so a wrong type in these fails too
	if _, err := b.str("code"); err != nil {
		return nil, err
	}
	if _, err := b.str("new_password"); err != nil {
		return nil, err
	}

	l := h.local
	ipKey := "ip:" + httpx.ClientIP(c.R)
	if l.ResetIPLimiter.IsBlocked(ipKey) {
		return failure(c, 429, "Too many reset requests from your network. Try again later.")
	}
	l.ResetIPLimiter.RecordFailure(ipKey)

	email := NormalizeEmail(rawEmail)
	emailKey := "email:" + email
	if IsValidEmail(email) && !l.ResetEmailLimiter.IsBlocked(emailKey) {
		l.ResetEmailLimiter.RecordFailure(emailKey)
		// Lookup and mail happen off the request so the response time doesn't reveal whether the account exists
		go h.sendResetCode(email)
	}

	msg := "If an account uses that email, we've sent it a reset code."
	return LocalAuthResponse{Success: true, Message: &msg}, nil
}

// sendResetCode issues a reset code for the local account with the email address and mails it.
func (h *handlers) sendResetCode(email string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Password reset email could not be sent: %v", r)
		}
	}()
	user := h.local.FindLocalUserByEmail(email)
	if user == nil || store.Deref(user.Type) == store.UserTypeBlocked {
		return
	}
	code, err := h.local.IssueResetCode(user)
	if err != nil {
		log.Printf("Password reset code could not be saved: %v", err)
		return
	}
	body := "Hello " + store.Deref(user.AuthID) + ",\n\n" +
		"Your password reset code is: " + code + "\n\n" +
		fmt.Sprintf("It expires in %d minutes. ", int(ResetCodeTTL.Minutes())) +
		"If you didn't ask to reset your password, you can ignore this email.\n"
	if err := h.mail.Send(email, "Your Pastefy password reset code", body); err != nil {
		log.Printf("Password reset email could not be sent: %v", err)
	}
}

// POST /api/v2/auth/local/password-reset/verify {"email","code"}
func (h *handlers) verifyPasswordReset(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("email"); err != nil {
		return nil, err
	}
	email, err := b.required("email")
	if err != nil {
		return nil, err
	}
	code, err := b.str("code")
	if err != nil {
		return nil, err
	}
	if _, err := b.str("new_password"); err != nil {
		return nil, err
	}
	user := h.local.FindLocalUserByEmail(NormalizeEmail(email))
	if !h.local.CheckResetCode(user, code, false) {
		return failure(c, 400, "That code is wrong or has expired")
	}
	return LocalAuthResponse{Success: true}, nil
}

// POST /api/v2/auth/local/password-reset/confirm {"email","code","new_password"}
func (h *handlers) confirmPasswordReset(c *httpx.Ctx) (any, error) {
	b, err := readBody(c)
	if err != nil {
		return nil, err
	}
	if err := b.requireAll("email"); err != nil {
		return nil, err
	}
	email, err := b.required("email")
	if err != nil {
		return nil, err
	}
	code, err := b.str("code")
	if err != nil {
		return nil, err
	}
	newPassword, err := b.str("new_password")
	if err != nil {
		return nil, err
	}
	if problem := ValidateNewPassword(store.Deref(newPassword)); problem != "" {
		return failure(c, 400, problem)
	}
	l := h.local
	user := l.FindLocalUserByEmail(NormalizeEmail(email))
	if !l.CheckResetCode(user, code, true) {
		return failure(c, 400, "That code is wrong or has expired")
	}
	if err := l.SetPassword(user, *newPassword, 0); err != nil {
		return nil, err
	}
	l.UserLimiter.Reset(signInUserKey(store.Deref(user.AuthID), c))
	msg := "Your password has been changed. Sign in with the new password."
	return LocalAuthResponse{Success: true, Message: &msg}, nil
}

// POST /api/v2/auth/logout ends the current browser session on the server, so its key stops working even if a copy
// of it remains. API keys and access tokens are left alone.
func (h *handlers) logout(c *httpx.Ctx) (any, error) {
	if c.AuthKey != nil && store.Deref(c.AuthKey.Type) == store.AuthKeyUser {
		if err := h.a.Store.DeleteAuthKey(c.AuthKey); err != nil {
			return nil, err
		}
	}
	return httpx.ActionResponse{Success: true}, nil
}
