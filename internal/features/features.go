// Package features registers every API area with the app, in the order the routes must be tried.
package features

import (
	"github.com/masonsmorales/pastefy-go/internal/api"
	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/auth"
	"github.com/masonsmorales/pastefy-go/internal/integrations"
	"github.com/masonsmorales/pastefy-go/internal/oauth"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
)

// Register adds the services, routes and commands of every feature. Integrations come first because the others
// read what they set up (AI, analytics, search, caches).
func Register(a *app.App) {
	integrations.Register(a)
	auth.Register(a)
	api.Register(a)
	pastes.Register(a)
	// Sign-in routes come after the API controllers, as in the Java server
	oauth.Register(a)
}
