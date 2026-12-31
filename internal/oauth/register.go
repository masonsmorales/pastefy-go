// Package oauth is sign-in with OAuth2 and OpenID Connect providers (InteraApps, Google, Microsoft, Discord, GitHub,
// Twitch and a custom provider), and the InteraApps external access endpoint.
package oauth

import (
	"log"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
)

// Register sets up the enabled providers (client id set and not "NONE"), their routes under /api/v2/auth/oauth2,
// POST /api/v2/auth/iaea and POST /api/v2/auth/exchange.
func Register(a *app.App) {
	s, err := Setup(a.Cfg, a)
	if err != nil {
		// The Java server failed to start on a bad provider setting too
		log.Fatalf("Sign-in provider setup failed: %v", err)
	}
	install(a, s)
}

// install registers the strategy's routes and start-up log lines.
func install(a *app.App, s *Strategy) {
	a.OAuthProviders = s.Providers()

	a.Router.Post(PassportPrefix+"/iaea", iaeaHandler(a, s))
	a.Router.Post(PassportPrefix+"/exchange", exchangeHandler(s.codes))
	s.CreateRoutes(a.Router)

	a.BeforeServe(func() {
		for _, name := range s.Providers() {
			log.Printf("ADDED %s as auth provider", name)
		}
	})
}

// enabled is the Java check: a provider is on when its client id is set and isn't "NONE" (any case).
func enabled(cfg *config.Config, name string) bool {
	return !strings.EqualFold(cfg.Get("oauth2."+name+".id", "NONE"), "NONE")
}

// Setup builds the strategy with every enabled provider, in a fixed order.
func Setup(cfg *config.Config, a *app.App) (*Strategy, error) {
	s := NewStrategy(a, cfg.ServerName())
	id := func(name string) string { return cfg.Get("oauth2."+name+".id", "") }
	secret := func(name string) string { return cfg.Get("oauth2."+name+".secret", "") }
	client := newJWSClient()

	if enabled(cfg, "interaapps") {
		s.usePlain("interaapps", &interaAppsProvider{
			clientID: id("interaapps"), secret: secret("interaapps"),
			scopes:      []string{"user:read", "contacts.accepted:read"},
			accountsURL: "https://accounts.interaapps.de", client: client,
		})
	}
	if enabled(cfg, "google") {
		p, err := newGoogleProvider(id("google"), secret("google"))
		if err != nil {
			return nil, err
		}
		s.useOIDC("google", p)
	}
	if enabled(cfg, "microsoft") {
		p, err := newMicrosoftProvider(id("microsoft"), secret("microsoft"), cfg.Get("oauth2.microsoft.tenant", "consumers"))
		if err != nil {
			return nil, err
		}
		s.useOIDC("microsoft", p)
	}
	if enabled(cfg, "discord") {
		s.usePlain("discord", &discordProvider{
			clientID: id("discord"), secret: secret("discord"),
			scopes: []string{"email", "identify"}, baseURL: "https://discord.com", client: client,
		})
	}
	if enabled(cfg, "github") {
		s.usePlain("github", &gitHubProvider{
			clientID: id("github"), secret: secret("github"),
			scopes: []string{"read:user", "user:email"},
			webURL: "https://github.com", apiURL: "https://api.github.com", client: client,
		})
	}
	if enabled(cfg, "twitch") {
		s.usePlain("twitch", &twitchProvider{
			clientID: id("twitch"), secret: secret("twitch"),
			scopes: []string{"user:read:email"},
			idURL:  "https://id.twitch.tv", apiURL: "https://api.twitch.tv/helix", client: client,
		})
	}
	if enabled(cfg, "oidc") {
		// A missing endpoint was the Java string "null" in the built URLs
		s.usePlain("oidc", &customProvider{
			clientID: id("oidc"), secret: secret("oidc"),
			authEndpoint:  cfg.Get("oauth2.oidc.authendpoint", "null"),
			tokenEndpoint: cfg.Get("oauth2.oidc.tokenendpoint", "null"),
			userinfoURL:   cfg.Get("oauth2.oidc.userinfoendpoint", "null"),
			scopes:        []string{"openid", "email", "profile"}, client: client,
		})
	}
	return s, nil
}
