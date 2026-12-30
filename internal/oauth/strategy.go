package oauth

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

const (
	// PassportPrefix is where the sign-in strategies register their routes.
	PassportPrefix = "/api/v2/auth"
	// OAuth2Prefix is the OAuth2 strategy's route prefix; each provider is under /api/v2/auth/oauth2/{name}.
	OAuth2Prefix = PassportPrefix + "/oauth2"
	// RememberCookie carries the "Remember me" choice through the provider's redirect.
	RememberCookie = "pastefy_remember"
)

// Strategy is the OAuth2 sign-in strategy with its providers.
type Strategy struct {
	a    *app.App
	host string
	flow *loginFlow

	names []string // in registration order
	oidc  map[string]*OIDCProvider
	plain map[string]plainProvider
}

// NewStrategy creates the strategy for the server's public origin.
func NewStrategy(a *app.App, host string) *Strategy {
	return &Strategy{a: a, host: host, flow: newLoginFlow(host), oidc: map[string]*OIDCProvider{}, plain: map[string]plainProvider{}}
}

func (s *Strategy) useOIDC(name string, p *OIDCProvider) {
	s.names = append(s.names, name)
	s.oidc[name] = p
}

func (s *Strategy) usePlain(name string, p plainProvider) {
	s.names = append(s.names, name)
	s.plain[name] = p
}

// Providers lists the enabled provider names in registration order.
func (s *Strategy) Providers() []string { return append([]string(nil), s.names...) }

// Has reports whether the provider is enabled.
func (s *Strategy) Has(name string) bool {
	_, o := s.oidc[name]
	_, p := s.plain[name]
	return o || p
}

// CreateRoutes registers GET /api/v2/auth/oauth2/{name} (start) and GET /api/v2/auth/oauth2/{name}/callback.
func (s *Strategy) CreateRoutes(r *httpx.Router) {
	for _, name := range s.names {
		name := name
		callbackPath := OAuth2Prefix + "/" + name + "/callback"
		callbackURL := s.host + callbackPath

		if oidc, ok := s.oidc[name]; ok {
			// OIDC providers: state + nonce + PKCE, bound to the browser by cookie
			cookiePath := OAuth2Prefix + "/" + name
			r.Get(OAuth2Prefix+"/"+name, func(c *httpx.Ctx) (any, error) {
				if err := s.flow.start(c, name, oidc, callbackURL, cookiePath); err != nil {
					return nil, startError(err)
				}
				s.setRememberCookie(c)
				return redirectResponse(c), nil
			})
			r.Get(callbackPath, func(c *httpx.Ctx) (any, error) {
				profile, err := s.flow.finish(c, name, oidc, callbackURL, cookiePath)
				if err != nil {
					return nil, err
				}
				if profile == nil {
					return nil, httpx.Errorf(400, "Sign-in failed or was cancelled. Please try again.")
				}
				return s.handleCallback(c, name, &callbackResult{profile: staticProfile(profile)})
			})
			continue
		}

		plain := s.plain[name]
		r.Get(OAuth2Prefix+"/"+name, func(c *httpx.Ctx) (any, error) {
			c.SetHeader("Location", plain.redirect(callbackURL))
			s.setRememberCookie(c)
			return redirectResponse(c), nil
		})
		r.Get(callbackPath, func(c *httpx.Ctx) (any, error) {
			cb, err := plain.callback(c.R.Context(), c.QueryValues(), callbackURL)
			if err != nil {
				return nil, providerError(err)
			}
			if cb == nil {
				// The Java callback handler dereferenced the missing callback
				return nil, &httpx.Error{Status: 500, Name: "NullPointerException"}
			}
			return s.handleCallback(c, name, cb)
		})
	}
}

// redirectResponse ends a handler with the 302 whose Location is already set, and an empty body.
func redirectResponse(c *httpx.Ctx) any {
	c.W.WriteHeader(http.StatusFound)
	c.MarkWritten()
	return nil
}

// startError is the 500 the Java server answered when an OIDC login couldn't start (an unreachable discovery
// document, too many pending logins).
func startError(err error) error {
	var oe *OIDCError
	if errors.As(err, &oe) {
		return &httpx.Error{Status: 500, Name: "OidcException", Message: oe.Msg}
	}
	return err
}

// providerError is the 500 for a failed provider exchange; the Java server ended these with a 500 too.
func providerError(err error) error {
	if errors.Is(err, errNPE) {
		return &httpx.Error{Status: 500, Name: "NullPointerException", Message: err.Error()}
	}
	return err
}

func staticProfile(p *Profile) func(ctx context.Context) (*Profile, error) {
	return func(context.Context) (*Profile, error) { return p, nil }
}

// setRememberCookie carries the "Remember me" choice through the provider's redirect. It only lengthens the session
// created for the browser that started the sign-in, so it needs no other protection.
func (s *Strategy) setRememberCookie(c *httpx.Ctx) {
	remember := strings.EqualFold(queryOr(c, "remember", "false"), "true")
	if remember {
		c.W.Header().Add("Set-Cookie", s.rememberCookie("1", 600, OAuth2Prefix))
	} else {
		c.W.Header().Add("Set-Cookie", s.rememberCookie("", 0, OAuth2Prefix))
	}
}

func (s *Strategy) rememberCookie(value string, maxAge int, path string) string {
	v := RememberCookie + "=" + value + "; Path=" + path + "; Max-Age=" + itoa(maxAge) + "; HttpOnly; SameSite=Lax"
	if strings.HasPrefix(s.host, "https://") {
		v += "; Secure"
	}
	return v
}

// takeRememberChoice reads and clears the "Remember me" choice on the provider's callback.
func (s *Strategy) takeRememberChoice(c *httpx.Ctx) bool {
	v, ok := readCookie(c.Header("Cookie"), RememberCookie)
	c.W.Header().Add("Set-Cookie", s.rememberCookie("", 0, OAuth2Prefix))
	return ok && v == "1"
}

var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// handleCallback finds or creates the user for the provider identity, refreshes their name, avatar and e-mail,
// starts a browser session and redirects to the web app's /auth page with the session key.
func (s *Strategy) handleCallback(c *httpx.Ctx, providerName string, cb *callbackResult) (any, error) {
	st := s.a.Store
	provider := store.ProviderEnum(providerName)
	profile, err := cb.profile(c.R.Context())
	if err != nil {
		return nil, providerError(err)
	}
	if profile.ID == nil || *profile.ID == "" {
		// Without an account id from the provider there is no one to sign in; never create a blank account
		return nil, httpx.Authentication("Sign-in failed: " + providerName + " didn't confirm which account signed in")
	}

	var user *store.User
	if profile.ID != nil {
		users := st.Users("WHERE `auth_id` = ? AND `auth_provider` = ? LIMIT 1", *profile.ID, provider)
		if len(users) > 0 {
			user = users[0]
		}
	}

	if user == nil {
		user = st.NewUser()
		base := ""
		if profile.Name != nil {
			base = nonAlnum.ReplaceAllString(*profile.Name, "")
		}
		// Names with no ASCII letters/digits (or very long ones) would give an empty or oversized unique name
		if base == "" {
			base = "user"
		}
		if len(base) > 28 {
			base = base[:28]
		}
		unique := base
		for i := 1; st.UserByName(unique) != nil; i++ {
			unique = base + itoa(i)
		}
		user.UniqueName = store.Ptr(unique)
		user.AuthID = profile.ID
		user.AuthProvider = store.Ptr(provider)
		if s.a.Cfg.Bool("pastefy.grantaccessrequired", false) {
			user.Type = store.Ptr(store.UserTypeAwaitingAccess)
		}
	}

	// On every sign-in the name, avatar and e-mail are updated
	user.Name = profile.Name
	user.Avatar = profile.Avatar
	user.Email = profile.Mail
	if err := st.SaveUser(user); err != nil {
		return nil, err
	}

	remember := s.takeRememberChoice(c)

	key := store.NewAuthKey(user.ID, store.AuthKeyUser)
	key.RefreshToken = cb.refreshToken
	key.AccessToken = cb.accessToken
	s.a.Sessions.Start(key, remember)
	if err := st.SaveAuthKey(key); err != nil {
		return nil, err
	}

	loc := "/auth?key=" + *key.Key
	if remember {
		loc += "&remember=1"
	}
	c.SetHeader("Location", loc)
	return redirectResponse(c), nil
}

// queryOr is exchange.query(name, default).
func queryOr(c *httpx.Ctx, name, def string) string {
	if c.QueryHas(name) {
		return c.Query(name)
	}
	return def
}

func itoa(i int) string { return strconv.Itoa(i) }
