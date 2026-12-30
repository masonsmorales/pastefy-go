package oauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

const (
	pendingTTL       = 10 * time.Minute
	maxPending       = 10_000
	oidcCookiePrefix = "pastefy_oidc_"
)

// loginFlow runs the browser side of an OIDC login: it stores the pending request server side (by state), binds it
// to the browser with an HttpOnly SameSite=Lax cookie, and on callback checks and consumes it exactly once before
// the code is exchanged.
//
// Pending logins live in memory, so a multi-instance deployment needs sticky sessions.
type loginFlow struct {
	mu            sync.Mutex
	pending       map[string]*pendingAuthorization
	secureCookies bool
	now           func() time.Time
}

func newLoginFlow(serverName string) *loginFlow {
	return &loginFlow{
		pending:       map[string]*pendingAuthorization{},
		secureCookies: strings.HasPrefix(serverName, "https://"),
		now:           time.Now,
	}
}

// start stores a new pending login, sets the binding cookie and redirects to the provider.
func (f *loginFlow) start(c *httpx.Ctx, providerName string, provider *OIDCProvider, callbackURL, cookiePath string) error {
	f.mu.Lock()
	f.purgeExpired()
	full := len(f.pending) >= maxPending
	f.mu.Unlock()
	if full {
		return oidcErr("Too many pending logins")
	}

	p, err := provider.begin(c.R.Context(), providerName, callbackURL)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.pending[p.state] = p
	f.mu.Unlock()

	c.W.Header().Set("Set-Cookie", f.cookie(providerName, p.browserBinding, cookiePath, int64(pendingTTL/time.Second)))
	c.SetHeader("Cache-Control", "no-store")
	c.SetHeader("Location", p.authorizationURL)
	return nil
}

// finish returns the verified profile, or nil when the login must be rejected (the reason is logged). An error is a
// malformed provider answer, which ends the request with a 500 as in the Java server.
func (f *loginFlow) finish(c *httpx.Ctx, providerName string, provider *OIDCProvider, callbackURL, cookiePath string) (*Profile, error) {
	// Always clear the binding cookie
	c.W.Header().Set("Set-Cookie", f.cookie(providerName, "", cookiePath, 0))
	c.SetHeader("Cache-Control", "no-store")

	if c.QueryHas("error") {
		log.Printf("OIDC %s login returned error=%s", providerName, sanitize(c.Query("error")))
		return nil, nil
	}
	if !c.QueryHas("state") {
		log.Printf("OIDC %s callback without state", providerName)
		return nil, nil
	}
	state := c.Query("state")

	f.mu.Lock()
	p := f.pending[state]
	delete(f.pending, state) // single use
	f.mu.Unlock()
	if p == nil || p.provider != providerName || p.createdAt.Add(pendingTTL).Before(f.now()) {
		log.Printf("OIDC %s callback with unknown, expired or mismatched state", providerName)
		return nil, nil
	}

	binding, ok := readCookie(c.Header("Cookie"), oidcCookiePrefix+providerName)
	if !ok {
		log.Printf("OIDC %s callback not bound to the browser that started it", providerName)
		return nil, nil
	}
	sum := sha256.Sum256([]byte(binding))
	if subtle.ConstantTimeCompare(sum[:], p.browserBindingHash[:]) != 1 {
		log.Printf("OIDC %s callback not bound to the browser that started it", providerName)
		return nil, nil
	}

	profile, err := provider.complete(c.R.Context(), c.Query("code"), callbackURL, p)
	if err != nil {
		if oe, isOIDC := err.(*OIDCError); isOIDC {
			log.Printf("OIDC %s login rejected: %s", providerName, oe.Msg)
			return nil, nil
		}
		return nil, err
	}
	return profile, nil
}

func (f *loginFlow) cookie(providerName, value, path string, maxAge int64) string {
	s := oidcCookiePrefix + providerName + "=" + value +
		"; Path=" + path +
		"; Max-Age=" + strconv.FormatInt(maxAge, 10) +
		"; HttpOnly; SameSite=Lax"
	if f.secureCookies {
		s += "; Secure"
	}
	return s
}

// purgeExpired drops pending logins older than the TTL; the caller holds f.mu.
func (f *loginFlow) purgeExpired() {
	cutoff := f.now().Add(-pendingTTL)
	for k, p := range f.pending {
		if p.createdAt.Before(cutoff) {
			delete(f.pending, k)
		}
	}
}

// readCookie finds a cookie in a Cookie header the way the Java code did: split on ";", trim, match the name
// before the first "=" exactly.
func readCookie(header, name string) (string, bool) {
	if header == "" {
		return "", false
	}
	for _, part := range strings.Split(header, ";") {
		p := strings.TrimSpace(part)
		if eq := strings.Index(p, "="); eq > 0 && p[:eq] == name {
			return p[eq+1:], true
		}
	}
	return "", false
}

var unsafeLogChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// sanitize keeps a provider's error code safe to log.
func sanitize(s string) string {
	s = unsafeLogChars.ReplaceAllString(s, "")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}
