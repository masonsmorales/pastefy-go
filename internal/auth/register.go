// Package auth ports the Java server's local accounts: username/password sign-in, registration, password change,
// password reset by emailed code, sign-out, the bootstrap admin account and the "pastefy admin" command.
package auth

import (
	"log"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/mail"
)

// Register adds this area's services, routes and commands.
func Register(a *app.App) {
	mailer := mail.New(a.Cfg)
	a.MailEnabled = mailer.Enabled
	local := NewLocal(a)
	h := &handlers{a: a, local: local, mail: mailer}
	h.routes()
	app.AddCommand(adminCommand())

	// Only for "pastefy start", as in the Java server's setupServer()
	a.BeforeServe(func() {
		if !a.LocalAuthEnabled {
			return
		}
		line := "ADDED local as auth provider"
		if a.LocalRegistrationEnabled {
			line += " (registration on)"
		}
		if a.PasswordResetEnabled() {
			line += " (password reset by email on)"
		}
		log.Println(line)
		local.EnsureDefaultAdmin(
			a.Cfg.Get("pastefy.localauth.admin.username", DefaultAdminUsername),
			a.Cfg.Get("pastefy.localauth.admin.password", ""),
			a.Cfg.Get("pastefy.localauth.admin.passwordfile", DefaultAdminPasswordFile))
	})
}
