package oauth

// In-process end-to-end tests: the real routes, a SQLite database and the mock identity provider answering for every
// provider host. Ports of the Java tests oidc_e2e.sh and oidc_callback_test.sh, plus the plain OAuth2 providers,
// Remember me, the access-required setting and POST /api/v2/auth/iaea.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/oauth/mockidp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

type env struct {
	t      *testing.T
	a      *app.App
	srv    *httptest.Server
	client *http.Client
	idp    *mockidp.IdP
	s      *Strategy
}

// newEnv starts the app with every provider configured and the mock IdP behind all provider hosts.
func newEnv(t *testing.T, extra map[string]string) *env {
	t.Helper()
	idp, err := mockidp.New()
	if err != nil {
		t.Fatal(err)
	}
	cert, certPEM, err := mockidp.Certificate(mockidp.Hosts)
	if err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewUnstartedServer(idp)
	mock.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	mock.StartTLS()
	t.Cleanup(mock.Close)

	cfg := config.New()
	settings := map[string]string{
		"database.driver":              "sqlite",
		"database.file":                filepath.Join(t.TempDir(), "test.sqlite"),
		"server.name":                  "http://localhost",
		"oauth2.interaapps.id":         "ia-client",
		"oauth2.interaapps.secret":     "ia-secret",
		"oauth2.google.id":             "g-client",
		"oauth2.google.secret":         "g-secret",
		"oauth2.microsoft.id":          "ms-client",
		"oauth2.microsoft.secret":      "ms-secret",
		"oauth2.discord.id":            "dc-client",
		"oauth2.discord.secret":        "dc-secret",
		"oauth2.github.id":             "gh-client",
		"oauth2.github.secret":         "gh-secret",
		"oauth2.twitch.id":             "tw-client",
		"oauth2.twitch.secret":         "tw-secret",
		"oauth2.oidc.id":               "custom-client",
		"oauth2.oidc.secret":           "custom-secret",
		"oauth2.oidc.authendpoint":     "https://idp.mock/oidc/authorize",
		"oauth2.oidc.tokenendpoint":    "https://idp.mock/oidc/token",
		"oauth2.oidc.userinfoendpoint": "https://idp.mock/oidc/userinfo",
	}
	for k, v := range extra {
		settings[k] = v
	}
	for k, v := range settings {
		if v == "" {
			continue
		}
		cfg.Set(k, v)
	}
	a, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate(true); err != nil {
		t.Fatal(err)
	}
	a.SetupMiddleware()
	s, err := Setup(cfg, a)
	if err != nil {
		t.Fatal(err)
	}

	// Every provider host dials the mock, which presents a certificate for all of them
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	mockAddr := mock.Listener.Addr().String()
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, mockAddr)
		},
	}
	for _, p := range s.oidc {
		p.client = &http.Client{Transport: tr, Timeout: oidcHTTPTimeout, CheckRedirect: p.client.CheckRedirect}
	}
	for _, p := range s.plain {
		var c *jwsClient
		switch v := p.(type) {
		case *interaAppsProvider:
			c = v.client
		case *discordProvider:
			c = v.client
		case *gitHubProvider:
			c = v.client
		case *twitchProvider:
			c = v.client
		case *customProvider:
			c = v.client
		}
		c.http.Transport = tr
	}
	install(a, s)
	// A route that shows who the session belongs to (GET /api/v2/user lives in another package)
	a.Router.Get("/test/whoami", func(c *httpx.Ctx) (any, error) {
		if c.User == nil {
			return map[string]any{"logged_in": false}, nil
		}
		return map[string]any{"logged_in": true, "id": c.User.ID, "name": c.User.Name, "provider": c.User.AuthProvider, "type": c.User.Type}, nil
	})

	srv := httptest.NewServer(a.Router)
	t.Cleanup(srv.Close)
	return &env{t: t, a: a, srv: srv, idp: idp, s: s, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type response struct {
	status int
	header http.Header
	body   string
}

func (e *env) get(path string, cookies ...string) response {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+path, nil)
	if len(cookies) > 0 {
		req.Header.Set("Cookie", strings.Join(cookies, "; "))
	}
	return e.do(req)
}

func (e *env) do(req *http.Request) response {
	e.t.Helper()
	res, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return response{res.StatusCode, res.Header, string(b)}
}

// cookieValue finds a Set-Cookie value by name.
func (r response) cookie(name string) (full, value string, ok bool) {
	for _, c := range r.header.Values("Set-Cookie") {
		if strings.HasPrefix(c, name+"=") {
			v := strings.TrimPrefix(c, name+"=")
			v, _, _ = strings.Cut(v, ";")
			return c, v, true
		}
	}
	return "", "", false
}

// oidcStart begins an OIDC login and returns the authorization URL's query and the binding cookie value.
func (e *env) oidcStart(provider string) (url.Values, string) {
	e.t.Helper()
	r := e.get(OAuth2Prefix + "/" + provider)
	if r.status != 302 {
		e.t.Fatalf("%s start: status %d %s", provider, r.status, r.body)
	}
	u, err := url.Parse(r.header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	_, binding, ok := r.cookie("pastefy_oidc_" + provider)
	if !ok {
		e.t.Fatalf("%s start: no binding cookie", provider)
	}
	return u.Query(), binding
}

// oidcLogin runs a whole OIDC login; tamper may be "badpkce" or "badnonce".
func (e *env) oidcLogin(provider, sub, name, email, tamper string) response {
	q, binding := e.oidcStart(provider)
	ch, nonce := q.Get("code_challenge"), q.Get("nonce")
	if tamper == "badpkce" {
		ch = "AAAA" + ch
	}
	if tamper == "badnonce" {
		nonce = "other-nonce"
	}
	code := mockidp.EncodeCode(nonce, ch, q.Get("client_id"), sub, name, email)
	return e.get(OAuth2Prefix+"/"+provider+"/callback?code="+code+"&state="+url.QueryEscape(q.Get("state")), "pastefy_oidc_"+provider+"="+binding)
}

// codeFrom checks that a callback redirected to /auth?code=<single-use code> and returns the code.
func codeFrom(t *testing.T, r response) string {
	t.Helper()
	loc := r.header.Get("Location")
	if r.status != 302 || !strings.HasPrefix(loc, "/auth?code=") {
		t.Fatalf("expected a redirect to /auth?code=, got %d %q %s", r.status, loc, r.body)
	}
	if strings.Contains(loc, "key=") {
		t.Fatalf("the session key is in the redirect: %q", loc)
	}
	c := strings.TrimPrefix(loc, "/auth?code=")
	c, _, _ = strings.Cut(c, "&")
	return c
}

// exchange posts a body to POST /api/v2/auth/exchange.
func (e *env) exchange(body string) response {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+PassportPrefix+"/exchange", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return e.do(req)
}

// keyFrom checks that a callback redirected to /auth?code=, trades the code for the session key as the web app does
// and returns the key.
func (e *env) keyFrom(r response) string {
	e.t.Helper()
	code := codeFrom(e.t, r)
	x := e.exchange(`{"code":"` + code + `"}`)
	var out struct {
		Success bool   `json:"success"`
		Key     string `json:"key"`
	}
	if x.status != 200 || json.Unmarshal([]byte(x.body), &out) != nil || !out.Success || out.Key == "" {
		e.t.Fatalf("exchange: %d %s", x.status, x.body)
	}
	return out.Key
}

// plainStart begins a plain OAuth2 sign-in and returns the authorization URL and the state cookie value.
func (e *env) plainStart(provider string) (*url.URL, string) {
	e.t.Helper()
	r := e.get(OAuth2Prefix + "/" + provider)
	if r.status != 302 {
		e.t.Fatalf("%s start: status %d %s", provider, r.status, r.body)
	}
	u, err := url.Parse(r.header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	_, state, ok := r.cookie(StateCookiePrefix + provider)
	if !ok || state == "" {
		e.t.Fatalf("%s start: no state cookie", provider)
	}
	return u, state
}

// plainLogin runs a plain OAuth2 sign-in in one browser: start, then the callback with the provider's code, the
// state from the authorization URL and the state cookie.
func (e *env) plainLogin(provider, code string, cookies ...string) response {
	e.t.Helper()
	u, state := e.plainStart(provider)
	cookies = append(cookies, StateCookiePrefix+provider+"="+state)
	return e.get(OAuth2Prefix+"/"+provider+"/callback?code="+code+"&state="+url.QueryEscape(u.Query().Get("state")), cookies...)
}

func (e *env) whoami(key string) map[string]any {
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/test/whoami", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	var out map[string]any
	json.Unmarshal([]byte(e.do(req).body), &out)
	return out
}

func (e *env) userByAuthID(id string) *store.User {
	users := e.a.Store.Users("WHERE `auth_id` = ?", id)
	if len(users) != 1 {
		e.t.Fatalf("%d users with auth_id %s", len(users), id)
	}
	return users[0]
}

const signInFailed = `{"success":false,"exception":"HTTPException","message":"Sign-in failed or was cancelled. Please try again.","error":true,"exists":false}`

// Port of oidc_e2e.sh.
func TestOIDCSignIn(t *testing.T) {
	e := newEnv(t, nil)
	for _, p := range []string{"microsoft", "google"} {
		r := e.oidcLogin(p, p+"-sub-42", "Mason Test", "mason@example.com", "")
		key := e.keyFrom(r)
		if full, v, ok := r.cookie("pastefy_oidc_" + p); !ok || v != "" || !strings.Contains(full, "Max-Age=0") {
			t.Errorf("%s: binding cookie not cleared: %q", p, full)
		}
		if r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: callback Cache-Control %q", p, r.header.Get("Cache-Control"))
		}
		if r.body != "" {
			t.Errorf("%s: redirect has a body: %q", p, r.body)
		}
		w := e.whoami(key)
		if w["logged_in"] != true || w["name"] != "Mason Test" || w["provider"] != strings.ToUpper(p) {
			t.Errorf("%s: session doesn't work: %v", p, w)
		}
		k := e.a.Store.AuthKeyByKey(key)
		if k == nil || k.AccessToken != nil || k.RefreshToken != nil || store.Deref(k.Type) != store.AuthKeyUser || store.Deref(k.Remember) {
			t.Errorf("%s: unexpected key %+v", p, k)
		}
		u := e.userByAuthID(p + "-sub-42")
		if store.Deref(u.UniqueName) != "MasonTest" && store.Deref(u.UniqueName) != "MasonTest1" {
			t.Errorf("%s: unique name %q", p, store.Deref(u.UniqueName))
		}
		if store.Deref(u.Email) != "mason@example.com" || store.Deref(u.Type) != store.UserTypeUser {
			t.Errorf("%s: user %+v", p, u)
		}

		// A second sign-in reuses the account and refreshes the profile
		e.keyFrom(e.oidcLogin(p, p+"-sub-42", "Mason Renamed", "new@example.com", ""))
		u = e.userByAuthID(p + "-sub-42")
		if store.Deref(u.Name) != "Mason Renamed" || store.Deref(u.Email) != "new@example.com" {
			t.Errorf("%s: profile not refreshed: %+v", p, u)
		}

		for _, tamper := range []string{"badpkce", "badnonce"} {
			r := e.oidcLogin(p, "s", "n", "e@x.com", tamper)
			if r.status != 400 || r.body != signInFailed {
				t.Errorf("%s %s: got %d %s", p, tamper, r.status, r.body)
			}
		}
	}
	// Both providers' accounts named "Mason Test" got distinct unique names
	if a, b := e.userByAuthID("google-sub-42"), e.userByAuthID("microsoft-sub-42"); store.Deref(a.UniqueName) == store.Deref(b.UniqueName) {
		t.Error("unique names collide")
	}

	e.keyFrom(e.oidcLogin("microsoft", "ms-guarani", "Ñandutí", "x@example.com", ""))
	if u := e.userByAuthID("ms-guarani"); store.Deref(u.UniqueName) != "andut" {
		t.Errorf("non-ASCII name gave unique name %q", store.Deref(u.UniqueName))
	}
	e.keyFrom(e.oidcLogin("google", "g-jp", "日本", "x@example.com", ""))
	if u := e.userByAuthID("g-jp"); store.Deref(u.UniqueName) != "user" {
		t.Errorf("name without ASCII letters gave unique name %q", store.Deref(u.UniqueName))
	}
	e.keyFrom(e.oidcLogin("google", "g-long", strings.Repeat("abcdefghij", 5), "x@example.com", ""))
	if u := e.userByAuthID("g-long"); store.Deref(u.UniqueName) != strings.Repeat("abcdefghij", 5)[:28] {
		t.Errorf("long name gave unique name %q", store.Deref(u.UniqueName))
	}
}

func TestOIDCStartResponse(t *testing.T) {
	e := newEnv(t, nil)
	r := e.get(OAuth2Prefix + "/google")
	loc := r.header.Get("Location")
	if !strings.HasPrefix(loc, "https://accounts.google.com/authorize?response_type=code&client_id=g-client&redirect_uri=http%3A%2F%2Flocalhost%2Fapi%2Fv2%2Fauth%2Foauth2%2Fgoogle%2Fcallback&scope=openid+email+profile&state=") ||
		!strings.HasSuffix(loc, "&code_challenge_method=S256&prompt=select_account") {
		t.Errorf("authorization URL %q", loc)
	}
	full, _, _ := r.cookie("pastefy_oidc_google")
	if !strings.HasSuffix(full, "; Path=/api/v2/auth/oauth2/google; Max-Age=600; HttpOnly; SameSite=Lax") {
		t.Errorf("binding cookie %q", full)
	}
	if rem, _, _ := r.cookie(RememberCookie); rem != "pastefy_remember=; Path=/api/v2/auth/oauth2; Max-Age=0; HttpOnly; SameSite=Lax" {
		t.Errorf("remember cookie %q", rem)
	}
	if r.header.Get("Cache-Control") != "no-store" || r.body != "" {
		t.Errorf("Cache-Control %q body %q", r.header.Get("Cache-Control"), r.body)
	}
	ms := e.get(OAuth2Prefix + "/microsoft").header.Get("Location")
	if !strings.HasPrefix(ms, "https://login.microsoftonline.com/authorize?") {
		t.Errorf("microsoft authorization URL %q", ms)
	}
}

// Port of oidc_callback_test.sh.
func TestOIDCCallbackRejections(t *testing.T) {
	e := newEnv(t, nil)
	cb := func(p, query string, cookies ...string) response {
		return e.get(OAuth2Prefix+"/"+p+"/callback?"+query, cookies...)
	}
	expect400 := func(name string, r response) {
		t.Helper()
		if r.status != 400 || r.body != signInFailed {
			t.Errorf("%s: got %d %s", name, r.status, r.body)
		}
	}
	for _, p := range []string{"google", "microsoft"} {
		expect400(p+": no state", cb(p, "code=abc"))
		expect400(p+": unknown state", cb(p, "code=abc&state=forged"))
		q, ck := e.oidcStart(p)
		expect400(p+": valid state but no cookie", cb(p, "code=abc&state="+q.Get("state")))
		expect400(p+": state is single-use", cb(p, "code=abc&state="+q.Get("state"), "pastefy_oidc_"+p+"="+ck))
		q, _ = e.oidcStart(p)
		expect400(p+": wrong cookie", cb(p, "code=abc&state="+q.Get("state"), "pastefy_oidc_"+p+"=wrong"))
		q, ck = e.oidcStart(p)
		expect400(p+": bogus code rejected by provider", cb(p, "code=bogus&state="+q.Get("state"), "pastefy_oidc_"+p+"="+ck))
		q, ck = e.oidcStart(p)
		expect400(p+": no code", cb(p, "state="+q.Get("state"), "pastefy_oidc_"+p+"="+ck))
		q, ck = e.oidcStart(p)
		expect400(p+": user cancelled", cb(p, "error=access_denied&state="+q.Get("state"), "pastefy_oidc_"+p+"="+ck))
	}
	q, ck := e.oidcStart("google")
	expect400("state from google on the microsoft callback", cb("microsoft", "code=x&state="+q.Get("state"), "pastefy_oidc_microsoft="+ck))

	// An expired pending login is refused
	q, ck = e.oidcStart("google")
	flow := strategyFlow(e)
	flow.mu.Lock()
	flow.pending[q.Get("state")].createdAt = time.Now().Add(-11 * time.Minute)
	flow.mu.Unlock()
	expect400("expired state", cb("google", "code=x&state="+q.Get("state"), "pastefy_oidc_google="+ck))
}

func strategyFlow(e *env) *loginFlow { return e.s.flow }

func TestRememberMe(t *testing.T) {
	e := newEnv(t, nil)
	r := e.get(OAuth2Prefix + "/google?remember=true")
	full, v, _ := r.cookie(RememberCookie)
	if v != "1" || full != "pastefy_remember=1; Path=/api/v2/auth/oauth2; Max-Age=600; HttpOnly; SameSite=Lax" {
		t.Errorf("remember cookie on start: %q", full)
	}
	u, _ := url.Parse(r.header.Get("Location"))
	q := u.Query()
	_, binding, _ := r.cookie("pastefy_oidc_google")
	code := mockidp.EncodeCode(q.Get("nonce"), q.Get("code_challenge"), q.Get("client_id"), "rem-1", "Rem", "rem@example.com")
	cbr := e.get(OAuth2Prefix+"/google/callback?code="+code+"&state="+q.Get("state"), "pastefy_oidc_google="+binding, "pastefy_remember=1")
	if !strings.HasSuffix(cbr.header.Get("Location"), "&remember=1") {
		t.Fatalf("callback location %q", cbr.header.Get("Location"))
	}
	if c, _, _ := cbr.cookie(RememberCookie); c != "pastefy_remember=; Path=/api/v2/auth/oauth2; Max-Age=0; HttpOnly; SameSite=Lax" {
		t.Errorf("remember cookie not cleared on callback: %q", c)
	}
	k := e.a.Store.AuthKeyByKey(e.keyFrom(cbr))
	if !store.Deref(k.Remember) || k.ExpiresAt == nil || time.Until(*k.ExpiresAt) < 29*24*time.Hour {
		t.Errorf("remembered key %+v", k)
	}

	// Plain providers set the same cookie
	gh := e.get(OAuth2Prefix + "/github?remember=TRUE")
	if _, v, _ := gh.cookie(RememberCookie); v != "1" {
		t.Error("github start didn't set the remember cookie")
	}
}

func TestSecureCookies(t *testing.T) {
	e := newEnv(t, map[string]string{"server.name": "https://paste.example"})
	r := e.get(OAuth2Prefix + "/google")
	full, _, _ := r.cookie("pastefy_oidc_google")
	if !strings.HasSuffix(full, "; SameSite=Lax; Secure") {
		t.Errorf("binding cookie without Secure: %q", full)
	}
	if rem, _, _ := r.cookie(RememberCookie); !strings.HasSuffix(rem, "; Secure") {
		t.Errorf("remember cookie without Secure: %q", rem)
	}
	if !strings.Contains(r.header.Get("Location"), "redirect_uri=https%3A%2F%2Fpaste.example%2Fapi%2Fv2%2Fauth%2Foauth2%2Fgoogle%2Fcallback") {
		t.Errorf("redirect_uri doesn't use SERVER_NAME: %s", r.header.Get("Location"))
	}
}

func TestPlainProviders(t *testing.T) {
	e := newEnv(t, nil)
	cb := "http%3A%2F%2Flocalhost%2Fapi%2Fv2%2Fauth%2Foauth2%2F"
	starts := map[string]string{
		"interaapps": "https://accounts.interaapps.de/auth/oauth2?client_id=ia-client&scope=user%3Aread+contacts.accepted%3Aread&redirect_uri=" + cb + "interaapps%2Fcallback",
		"discord":    "https://discord.com/api/oauth2/authorize?response_type=code&client_id=dc-client&prompt=consent&scope=email+identify&redirect_uri=" + cb + "discord%2Fcallback",
		"github":     "https://github.com/login/oauth/authorize?client_id=gh-client&scope=read%3Auser+user%3Aemail&redirect_uri=" + cb + "github%2Fcallback",
		"twitch":     "https://id.twitch.tv/oauth2/authorize?client_id=tw-client&response_type=code&scope=user%3Aread%3Aemail&redirect_uri=" + cb + "twitch%2Fcallback&force_verify=false",
		"oidc":       "https://idp.mock/oidc/authorize?response_type=code&client_id=custom-client&redirect_uri=" + cb + "oidc%2Fcallback&scope=openid+email+profile&prompt=consent",
	}
	for p, want := range starts {
		r := e.get(OAuth2Prefix + "/" + p)
		full, state, _ := r.cookie(StateCookiePrefix + p)
		if r.status != 302 || len(state) != 43 || r.header.Get("Location") != want+"&state="+state {
			t.Errorf("%s start: %d %q, want %q with state %q", p, r.status, r.header.Get("Location"), want, state)
		}
		if wantCookie := StateCookiePrefix + p + "=" + state + "; Path=/api/v2/auth/oauth2/" + p + "; Max-Age=600; HttpOnly; SameSite=Lax"; full != wantCookie {
			t.Errorf("%s start: state cookie %q, want %q", p, full, wantCookie)
		}
		if _, ok := r.header["Cache-Control"]; ok {
			t.Errorf("%s start: unexpected Cache-Control", p)
		}
		// Each start gets a fresh state
		if _, again, _ := e.get(OAuth2Prefix + "/" + p).cookie(StateCookiePrefix + p); again == state {
			t.Errorf("%s start: state reused", p)
		}
	}

	type expect struct{ authID, name, mail, avatar string }
	cases := map[string]expect{
		"interaapps": {"77", "IA User", "ia@example.com", "https://ia.test/77"},
		"discord":    {"555", "dcuser", "dc@example.com", "https://cdn.discordapp.com/avatars/555/hash555.png"},
		"github":     {"12345", "GH User", "gh@example.com", "https://avatars.test/12345"},
		"twitch":     {"888", "twitchy", "tw@example.com", "https://twitch.test/888"},
		"oidc":       {"custom-sub", "Custom User", "c@example.com", "https://oidc.test/custom-sub"},
	}
	for p, x := range cases {
		code := mockidp.EncodeCode(x.authID, x.name, x.mail)
		r := e.plainLogin(p, code)
		if full, v, ok := r.cookie(StateCookiePrefix + p); !ok || v != "" || !strings.Contains(full, "Max-Age=0") {
			t.Errorf("%s: state cookie not cleared: %q", p, full)
		}
		key := e.keyFrom(r)
		u := e.userByAuthID(x.authID)
		if store.Deref(u.AuthProvider) != store.ProviderEnum(p) || store.Deref(u.Name) != x.name || store.Deref(u.Email) != x.mail || store.Deref(u.Avatar) != x.avatar {
			t.Errorf("%s: user %s/%s/%s/%s/%s", p, store.Deref(u.AuthProvider), store.Deref(u.Name), store.Deref(u.Email), store.Deref(u.Avatar), store.Deref(u.UniqueName))
		}
		k := e.a.Store.AuthKeyByKey(key)
		if store.Deref(k.AccessToken) != "at."+code || store.Deref(k.RefreshToken) != "rt."+code {
			t.Errorf("%s: provider tokens not stored as in Java: %v %v", p, k.AccessToken, k.RefreshToken)
		}
		if _, ok := r.header["Cache-Control"]; ok {
			t.Errorf("%s callback: unexpected Cache-Control", p)
		}
	}

	// What the mock received matches what the Java providers sent
	for _, req := range e.idp.Requests() {
		switch {
		case req.Host == "github.com":
			if req.Header.Get("Accept") != "application/json" || req.Form.Get("client_secret") != "gh-secret" || req.Form.Has("grant_type") {
				t.Errorf("github token request %+v", req)
			}
		case req.Host == "api.github.com":
			if !strings.HasPrefix(req.Header.Get("Authorization"), "token at.") {
				t.Errorf("github API auth %q", req.Header.Get("Authorization"))
			}
		case req.Host == "discord.com" && req.Method == "GET":
			if req.Path != "//api/users/@me" || req.Header.Get("User-Agent") != "JWSPassportClient/1" {
				t.Errorf("discord profile request %s %q", req.Path, req.Header.Get("User-Agent"))
			}
		case req.Host == "discord.com":
			if req.Form.Get("scope") != "email identify" || req.Form.Get("grant_type") != "authorization_code" {
				t.Errorf("discord token request %v", req.Form)
			}
		case req.Host == "api.twitch.tv":
			if req.Header.Get("Client-Id") != "tw-client" {
				t.Errorf("twitch Client-Id %q", req.Header.Get("Client-Id"))
			}
		case req.Host == "accounts.interaapps.de" && req.Method == "POST":
			if req.Form.Get("client_id") != "ia-client" || !strings.HasPrefix(req.Header.Get("Content-Type"), "application/json") {
				t.Errorf("interaapps token request %v", req.Form)
			}
		case req.Path == "/oidc/token":
			if req.Header.Get("User-Agent") != "PastefyOIDCClient/1" || req.Form.Get("scope") != "openid email profile" {
				t.Errorf("custom token request %v", req.Form)
			}
		}
	}

	// GitHub: a null "name" gives no name (the Java code used login only when the key was absent)
	e.keyFrom(e.plainLogin("github", mockidp.EncodeCode("999", "~", "n@example.com")))
	if u := e.userByAuthID("999"); u.Name != nil || store.Deref(u.UniqueName) != "user" {
		t.Errorf("github null name: %v %q", u.Name, store.Deref(u.UniqueName))
	}

}

// Plain OAuth2 callbacks are refused, and never create an account or a session, without the state of a sign-in
// started in the same browser, without a code, or with a code the provider rejects.
func TestPlainCallbackRejections(t *testing.T) {
	e := newEnv(t, nil)
	good := func() string { return mockidp.EncodeCode("rej-1", "Rejected", "r@example.com") }
	cb := func(p, query string, cookies ...string) response {
		return e.get(OAuth2Prefix+"/"+p+"/callback?"+query, cookies...)
	}
	stateOf := func(u *url.URL) string { return url.QueryEscape(u.Query().Get("state")) }
	// The mock sends InteraApps and GitHub ids as JSON numbers, which can't be empty
	stringIDs := []string{"discord", "twitch", "oidc"}
	cases := []struct {
		name string
		run  func(p string) response
	}{
		{"no state and no cookie (login CSRF)", func(p string) response { return cb(p, "code="+good()) }},
		{"forged state, no cookie", func(p string) response { return cb(p, "code="+good()+"&state=forged") }},
		{"state from the URL but no cookie", func(p string) response {
			u, _ := e.plainStart(p)
			return cb(p, "code="+good()+"&state="+stateOf(u))
		}},
		{"cookie but no state", func(p string) response {
			_, st := e.plainStart(p)
			return cb(p, "code="+good(), StateCookiePrefix+p+"="+st)
		}},
		{"state that doesn't match the cookie", func(p string) response {
			_, st := e.plainStart(p)
			return cb(p, "code="+good()+"&state=other", StateCookiePrefix+p+"="+st)
		}},
		{"empty state and empty cookie", func(p string) response {
			return cb(p, "code="+good()+"&state=", StateCookiePrefix+p+"=")
		}},
		{"state of another browser's sign-in", func(p string) response {
			theirs, _ := e.plainStart(p)
			_, mine := e.plainStart(p)
			return cb(p, "code="+good()+"&state="+stateOf(theirs), StateCookiePrefix+p+"="+mine)
		}},
		{"cookie of another provider", func(p string) response {
			other := "github"
			if p == "github" {
				other = "discord"
			}
			u, st := e.plainStart(other)
			return cb(p, "code="+good()+"&state="+stateOf(u), StateCookiePrefix+other+"="+st)
		}},
		{"no code", func(p string) response {
			u, st := e.plainStart(p)
			return cb(p, "state="+stateOf(u), StateCookiePrefix+p+"="+st)
		}},
		{"blank code", func(p string) response {
			u, st := e.plainStart(p)
			return cb(p, "code=+&state="+stateOf(u), StateCookiePrefix+p+"="+st)
		}},
		{"user cancelled at the provider", func(p string) response {
			u, st := e.plainStart(p)
			return cb(p, "error=access_denied&code="+good()+"&state="+stateOf(u), StateCookiePrefix+p+"="+st)
		}},
		{"code the provider rejects", func(p string) response { return e.plainLogin(p, "deny") }},
		{"profile with an empty account id", func(p string) response {
			return e.plainLogin(p, mockidp.EncodeCode("", "No Id", "noid@example.com"))
		}},
		{"profile with a blank account id", func(p string) response {
			return e.plainLogin(p, mockidp.EncodeCode("  ", "No Id", "noid@example.com"))
		}},
	}
	providers := []string{"interaapps", "discord", "github", "twitch", "oidc"}
	countUsers := func() int { return e.a.DB.Count("SELECT COUNT(*) FROM `pastefy_users`") }
	countKeys := func() int { return e.a.DB.Count("SELECT COUNT(*) FROM `pastefy_auth_keys`") }
	for _, tc := range cases {
		ps := providers
		if strings.HasPrefix(tc.name, "profile with") {
			ps = stringIDs
		}
		for _, p := range ps {
			t.Run(tc.name+"/"+p, func(t *testing.T) {
				users, keys := countUsers(), countKeys()
				r := tc.run(p)
				if r.status != 400 || r.body != signInFailed {
					t.Errorf("got %d %s", r.status, r.body)
				}
				if loc := r.header.Get("Location"); loc != "" {
					t.Errorf("redirected to %q", loc)
				}
				if full, v, ok := r.cookie(StateCookiePrefix + p); !ok || v != "" || !strings.Contains(full, "Max-Age=0") {
					t.Errorf("state cookie not cleared: %q", full)
				}
				if n := countUsers(); n != users {
					t.Errorf("%d accounts created", n-users)
				}
				if n := countKeys(); n != keys {
					t.Errorf("%d sessions created", n-keys)
				}
			})
		}
	}

	// The callback clears the state cookie, so the browser can't use the state again
	for i, p := range providers {
		r := e.plainLogin(p, mockidp.EncodeCode(strconv.Itoa(9100+i), "Once", "o@example.com"))
		e.keyFrom(r)
		if _, v, _ := r.cookie(StateCookiePrefix + p); v != "" {
			t.Errorf("%s: state cookie kept after the callback", p)
		}
	}
	if n := e.a.DB.Count("SELECT COUNT(*) FROM `pastefy_users` WHERE (`auth_id` IS NULL OR `auth_id` = '') AND `auth_provider` != 'LOCAL'"); n != 0 {
		t.Errorf("%d accounts without a provider id", n)
	}
}

func TestPlainSecureStateCookie(t *testing.T) {
	e := newEnv(t, map[string]string{"server.name": "https://paste.example"})
	full, _, _ := e.get(OAuth2Prefix + "/discord").cookie(StateCookiePrefix + "discord")
	if !strings.HasSuffix(full, "; HttpOnly; SameSite=Lax; Secure") {
		t.Errorf("state cookie without Secure: %q", full)
	}
}

func TestGrantAccessRequired(t *testing.T) {
	e := newEnv(t, map[string]string{"pastefy.grantaccessrequired": "true"})
	e.keyFrom(e.oidcLogin("google", "await-1", "Waiting", "w@example.com", ""))
	if u := e.userByAuthID("await-1"); store.Deref(u.Type) != store.UserTypeAwaitingAccess {
		t.Errorf("type %q", store.Deref(u.Type))
	}
}

func TestIAEA(t *testing.T) {
	e := newEnv(t, nil)
	e.keyFrom(e.plainLogin("interaapps", mockidp.EncodeCode("4242", "Ext User", "x@example.com")))
	post := func(body string) response {
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v2/auth/iaea", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		return e.do(req)
	}
	if r := post(`{"app_id":"ia-client","app_secret":"wrong","user_id":"4242","app_scope_list":[]}`); r.status != 401 {
		t.Errorf("wrong secret: %d %s", r.status, r.body)
	}
	if r := post(`{"app_id":"ia-client","app_secret":"ia-secret","user_id":"nobody","app_scope_list":[]}`); r.status != 404 {
		t.Errorf("unknown user: %d %s", r.status, r.body)
	}
	r := post(`{"app_id":"ia-client","app_secret":"ia-secret","user_id":"4242","app_scope_list":["pastes:read","folders"]}`)
	if r.status != 200 || len(r.body) != 60 {
		t.Fatalf("good request: %d %s", r.status, r.body)
	}
	k := e.a.Store.AuthKeyByKey(r.body)
	if store.Deref(k.Type) != store.AuthKeyAccessToken || store.Deref(k.Scopes) != `["pastes:read","folders"]` || k.ExpiresAt != nil {
		t.Errorf("key %+v scopes %v", k, store.Deref(k.Scopes))
	}
	if w := e.whoami(r.body); w["logged_in"] != true {
		t.Errorf("access token doesn't sign in: %v", w)
	}

	none := newEnv(t, map[string]string{"oauth2.interaapps.id": "NONE"})
	req, _ := http.NewRequest(http.MethodPost, none.srv.URL+"/api/v2/auth/iaea", strings.NewReader(`{}`))
	if r := none.do(req); r.status != 404 {
		t.Errorf("not configured: %d", r.status)
	}
}

func TestProviderSelection(t *testing.T) {
	e := newEnv(t, map[string]string{"oauth2.discord.id": "none", "oauth2.twitch.id": ""})
	got := strings.Join(e.a.OAuthProviders, ",")
	if got != "interaapps,google,microsoft,github,oidc" {
		t.Errorf("providers %s", got)
	}
	if r := e.get(OAuth2Prefix + "/discord"); r.status == 302 {
		t.Error("disabled provider has a route")
	}
}

func TestOIDCStartFailsWhenDiscoveryUnreachable(t *testing.T) {
	e := newEnv(t, nil)
	g := e.s.oidc["google"]
	g.discoveryURL = "https://127.0.0.1:1/.well-known/openid-configuration"
	g.client = oidcHTTPClient()
	r := e.get(OAuth2Prefix + "/google")
	if r.status != 500 || r.body != `{"success":false,"exception":"OidcException","error":true,"exists":false}` {
		t.Errorf("got %d %s", r.status, r.body)
	}
	if _, _, ok := r.cookie("pastefy_oidc_google"); ok {
		t.Error("binding cookie set on a failed start")
	}
}

// A provider that answers without an account id never gets a blank account signed in.
func TestCallbackWithoutAccountIDRefused(t *testing.T) {
	e := newEnv(t, nil)
	req := httptest.NewRequest(http.MethodGet, OAuth2Prefix+"/discord/callback", nil)
	w := httptest.NewRecorder()
	before := e.a.DB.Count("SELECT COUNT(*) FROM `pastefy_users`")
	var gotErr error
	e.a.Router.Get("/test-blank-profile", func(c *httpx.Ctx) (any, error) {
		_, gotErr = e.s.handleCallback(c, "discord", &callbackResult{profile: staticProfile(&Profile{Name: store.Ptr("nobody")})})
		return nil, gotErr
	})
	req.URL.Path = "/test-blank-profile"
	e.a.Router.ServeHTTP(w, req)
	if w.Code != 400 || w.Body.String() != signInFailed {
		t.Errorf("got %d %s", w.Code, w.Body.String())
	}
	if after := e.a.DB.Count("SELECT COUNT(*) FROM `pastefy_users`"); after != before {
		t.Errorf("%d accounts created", after-before)
	}
}
