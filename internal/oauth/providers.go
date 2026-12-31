package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Profile is the identity a provider returned. Fields are nil when the provider didn't give them.
type Profile struct {
	ID     *string
	Name   *string
	Mail   *string
	Avatar *string
}

// callbackResult is what a provider's callback yields: the provider tokens (plain OAuth2 providers only; OIDC
// providers keep none) and a way to load the profile.
type callbackResult struct {
	accessToken  *string
	refreshToken *string
	profile      func(ctx context.Context) (*Profile, error)
}

// plainProvider is a plain OAuth2 provider (no PKCE or ID token). The strategy adds the state and checks it.
type plainProvider interface {
	// redirect is the provider's authorization URL, without the state.
	redirect(callbackURL string) string
	// callback exchanges the code. A nil result or an error means the provider refused; the callback is then refused
	// with a 400 and no account is created.
	callback(ctx context.Context, query url.Values, callbackURL string) (*callbackResult, error)
}

// ---- OIDC providers ----------------------------------------------------------------------------------------------

// GoogleDiscoveryURL is Google's OpenID Connect discovery document.
const GoogleDiscoveryURL = "https://accounts.google.com/.well-known/openid-configuration"

// newGoogleProvider is Google sign-in via OpenID Connect (personal Google accounts and Workspace accounts).
// Redirect URI to register: {SERVER_NAME}/api/v2/auth/oauth2/google/callback
func newGoogleProvider(clientID, secret string) (*OIDCProvider, error) {
	p, err := newOIDCProvider(clientID, secret, GoogleDiscoveryURL)
	if err != nil {
		return nil, err
	}
	// Lets you pick which signed-in Google account to use
	p.extraParams = []param{{"prompt", "select_account"}}
	// Google documents both forms for ID tokens
	p.validIssuer = func(_ context.Context, _ *OIDCProvider, iss *string, _ jsonObject) (bool, error) {
		return iss != nil && (*iss == "https://accounts.google.com" || *iss == "accounts.google.com"), nil
	}
	return p, nil
}

var (
	msTenantPattern = regexp.MustCompile(`^[A-Za-z0-9.-]{1,100}$`)
	guidPattern     = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)
)

// microsoftDiscoveryURL picks the authority: consumers (default, personal Microsoft accounts only), common
// (personal and work/school), organizations, or a tenant ID or domain (work/school accounts).
func microsoftDiscoveryURL(tenant string) (string, error) {
	t := strings.TrimSpace(tenant)
	if t == "" {
		t = "consumers"
	}
	if !msTenantPattern.MatchString(t) {
		return "", errors.New("Invalid Microsoft tenant: " + t)
	}
	return "https://login.microsoftonline.com/" + t + "/v2.0/.well-known/openid-configuration", nil
}

// newMicrosoftProvider is Microsoft identity platform (v2.0) sign-in via OpenID Connect.
// Redirect URI to register: {SERVER_NAME}/api/v2/auth/oauth2/microsoft/callback
func newMicrosoftProvider(clientID, secret, tenant string) (*OIDCProvider, error) {
	discovery, err := microsoftDiscoveryURL(tenant)
	if err != nil {
		return nil, err
	}
	p, err := newOIDCProvider(clientID, secret, discovery)
	if err != nil {
		return nil, err
	}
	p.extraParams = []param{{"prompt", "select_account"}}
	p.validIssuer = microsoftIssuer
	return p, nil
}

// microsoftIssuer accepts the discovery issuer; for common/organizations the issuer is per tenant, taken from the
// signed tid claim.
func microsoftIssuer(ctx context.Context, p *OIDCProvider, iss *string, claims jsonObject) (bool, error) {
	meta, err := p.getMetadata(ctx)
	if err != nil {
		return false, err
	}
	expected, err := asPrimitiveString(meta["issuer"], "issuer")
	if err != nil {
		return false, err
	}
	if strings.Contains(expected, "{tenantid}") {
		if !claims.has("tid") {
			return false, nil
		}
		tid, err := asPrimitiveString(claims["tid"], "tid")
		if err != nil {
			return false, err
		}
		if !guidPattern.MatchString(tid) {
			return false, nil
		}
		expected = strings.ReplaceAll(expected, "{tenantid}", tid)
	}
	return iss != nil && *iss == expected, nil
}

// ---- HTTP for the plain providers ------------------------------------------------------------------------------

// jwsClient mirrors the javawebstack HTTP client the plain providers used: 5-second connect and read timeouts, no
// redirects, and the answer read as JSON (or as a form when the server says so) whatever its status.
type jwsClient struct{ http *http.Client }

func newJWSClient() *jwsClient {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	t.ResponseHeaderTimeout = 5 * time.Second
	return &jwsClient{http: &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type header struct{ name, value string }

// do sends the request and parses the answer.
func (j *jwsClient) do(ctx context.Context, method, rawURL, contentType string, body string, headers ...header) (any, error) {
	var r io.Reader
	if body != "" || contentType != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
	if err != nil {
		return nil, fmt.Errorf("bad provider URL: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for _, h := range headers {
		req.Header.Set(h.name, h.value)
	}
	res, err := j.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request to %s failed: %s", req.URL.Hostname(), errKind(err))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxProviderResponse))
	if err != nil {
		return nil, fmt.Errorf("reading the answer from %s failed", req.URL.Hostname())
	}
	if res.Header.Get("Content-Type") == "application/x-www-form-urlencoded" {
		vals, err := url.ParseQuery(string(data))
		if err != nil {
			return nil, fmt.Errorf("unreadable form answer from %s", req.URL.Hostname())
		}
		o := jsonObject{}
		for k := range vals {
			o[k] = vals.Get(k)
		}
		return map[string]any(o), nil
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("unreadable answer from %s (HTTP %d)", req.URL.Hostname(), res.StatusCode)
	}
	return v, nil
}

// object is AbstractElement.object(): the answer must be a JSON object.
func object(v any, what string) (jsonObject, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errCoerce{what}
	}
	return jsonObject(m), nil
}

// optString is AbstractObject.string(key): nil when missing or null.
func (o jsonObject) optString(key string) (*string, error) {
	return abstractString(o[key], key)
}

// reqString is get(key).string(): a missing key was a NullPointerException in Java.
func (o jsonObject) reqString(key string) (*string, error) {
	v, ok := o[key]
	if !ok {
		return nil, errNPE
	}
	return abstractString(v, key)
}

// numberString is get(key).number().toString(): numbers in plain form, numeric strings parsed, anything else an
// error (a missing key or null was a NullPointerException in Java).
func (o jsonObject) numberString(key string) (*string, error) {
	v, ok := o[key]
	if !ok || v == nil {
		return nil, errNPE
	}
	switch t := v.(type) {
	case json.Number:
		s, err := javaNumberString(t)
		if err != nil {
			return nil, errCoerce{key}
		}
		return &s, nil
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64); err == nil {
			s := strconv.FormatInt(n, 10)
			return &s, nil
		}
		return nil, errCoerce{key}
	case bool:
		s := "0"
		if t {
			s = "1"
		}
		return &s, nil
	default:
		return nil, errCoerce{key}
	}
}

// errNPE stands for the Java server's NullPointerException on a missing value.
var errNPE = errors.New("missing value in the provider's answer")

// queryString builds a javawebstack QueryString body: null values are left out.
func queryString(pairs ...any) string {
	var params []param
	for i := 0; i+1 < len(pairs); i += 2 {
		v, ok := pairs[i+1].(*string)
		if ok && v == nil {
			continue
		}
		if ok {
			params = append(params, param{pairs[i].(string), *v})
		} else {
			params = append(params, param{pairs[i].(string), pairs[i+1].(string)})
		}
	}
	return formEncode(params)
}

// queryCode is queryParameters.string("code"): nil when the callback had no code.
func queryCode(q url.Values) *string {
	if !q.Has("code") {
		return nil
	}
	s := q.Get("code")
	return &s
}

const formType = "application/x-www-form-urlencoded"

// ---- InteraApps ----------------------------------------------------------------------------------------------------

type interaAppsProvider struct {
	clientID, secret string
	scopes           []string
	accountsURL      string // https://accounts.interaapps.de
	client           *jwsClient
}

func (p *interaAppsProvider) redirect(callbackURL string) string {
	return p.accountsURL + "/auth/oauth2?client_id=" + p.clientID +
		"&scope=" + javaURLEncode(strings.Join(p.scopes, " ")) +
		"&redirect_uri=" + javaURLEncode(callbackURL)
}

func (p *interaAppsProvider) callback(ctx context.Context, q url.Values, _ string) (*callbackResult, error) {
	body := map[string]any{"client_id": p.clientID, "client_secret": p.secret, "code": queryCode(q)}
	b, _ := json.Marshal(body)
	res, err := p.client.do(ctx, http.MethodPost, p.accountsURL+"/api/v2/authorization/oauth2/access_token", "application/json", string(b))
	if err != nil {
		return nil, err
	}
	data, err := object(res, "token answer")
	if err != nil {
		return nil, err
	}
	success, ok := data["success"].(bool)
	if !ok {
		return nil, errNPE
	}
	if !success {
		return nil, nil
	}
	list, ok := data["scope_list"].([]any)
	if !ok {
		return nil, errNPE
	}
	for _, s := range list {
		str, err := abstractString(s, "scope_list")
		if err != nil {
			return nil, err
		}
		if str == nil || !contains(p.scopes, *str) {
			return nil, nil
		}
	}
	access, err := data.optString("access_token")
	if err != nil {
		return nil, err
	}
	refresh, err := data.optString("refresh_token")
	if err != nil {
		return nil, err
	}
	return &callbackResult{accessToken: access, refreshToken: refresh, profile: func(ctx context.Context) (*Profile, error) {
		res, err := p.client.do(ctx, http.MethodGet, p.accountsURL+"/api/v2/user", "", "", bearer(access))
		if err != nil {
			return nil, err
		}
		u, err := object(res, "user")
		if err != nil {
			return nil, err
		}
		prof := &Profile{}
		if u.has("id") {
			if prof.ID, err = u.numberString("id"); err != nil {
				return nil, err
			}
		}
		if u.has("name") {
			if prof.Name, err = u.reqString("name"); err != nil {
				return nil, err
			}
		}
		if u.has("mail") {
			if prof.Mail, err = u.reqString("mail"); err != nil {
				return nil, err
			}
		}
		if u.has("profile_picture") {
			if prof.Avatar, err = u.reqString("profile_picture"); err != nil {
				return nil, err
			}
		}
		return prof, nil
	}}, nil
}

// ---- Discord ------------------------------------------------------------------------------------------------------

type discordProvider struct {
	clientID, secret string
	scopes           []string
	baseURL          string // https://discord.com
	client           *jwsClient
}

func (p *discordProvider) redirect(callbackURL string) string {
	return p.baseURL + "/api/oauth2/authorize?response_type=code&client_id=" + p.clientID +
		"&prompt=consent&scope=" + javaURLEncode(strings.Join(p.scopes, " ")) +
		"&redirect_uri=" + javaURLEncode(callbackURL)
}

func (p *discordProvider) callback(ctx context.Context, q url.Values, callbackURL string) (*callbackResult, error) {
	res, err := p.client.do(ctx, http.MethodPost, p.baseURL+"/api/oauth2/token", formType,
		queryString("client_id", p.clientID, "client_secret", p.secret, "code", queryCode(q),
			"grant_type", "authorization_code", "redirect_uri", callbackURL, "scope", strings.Join(p.scopes, " ")),
		header{"User-Agent", "JWSPassportClient/1"})
	if err != nil {
		return nil, err
	}
	data, err := object(res, "token answer")
	if err != nil {
		return nil, err
	}
	access, err := data.optString("access_token")
	if err != nil {
		return nil, err
	}
	if access == nil || *access == "" {
		// Discord refused the code (no access token): the callback is refused and no account is created
		return nil, nil
	}
	refresh, err := data.optString("refresh_token")
	if err != nil {
		return nil, err
	}
	return &callbackResult{accessToken: access, refreshToken: refresh, profile: func(ctx context.Context) (*Profile, error) {
		// The Java client's base URL ended in "/", so the path really had a double slash
		res, err := p.client.do(ctx, http.MethodGet, p.baseURL+"//api/users/@me", "", "",
			bearer(access), header{"User-Agent", "JWSPassportClient/1"})
		if err != nil {
			return nil, err
		}
		d, err := object(res, "user")
		if err != nil {
			return nil, err
		}
		prof := &Profile{}
		if d.has("id") {
			if prof.ID, err = d.reqString("id"); err != nil {
				return nil, err
			}
			if d.has("avatar") {
				av, err := d.reqString("avatar")
				if err != nil {
					return nil, err
				}
				// Java string concatenation wrote a null hash as "null"
				s := "https://cdn.discordapp.com/avatars/" + nullStr(prof.ID) + "/" + nullStr(av) + ".png"
				prof.Avatar = &s
			}
		}
		if d.has("username") {
			if prof.Name, err = d.reqString("username"); err != nil {
				return nil, err
			}
		}
		if d.has("email") {
			if prof.Mail, err = d.reqString("email"); err != nil {
				return nil, err
			}
		}
		return prof, nil
	}}, nil
}

// ---- GitHub -------------------------------------------------------------------------------------------------------

type gitHubProvider struct {
	clientID, secret string
	scopes           []string
	webURL           string // https://github.com
	apiURL           string // https://api.github.com
	client           *jwsClient
}

func (p *gitHubProvider) redirect(callbackURL string) string {
	return p.webURL + "/login/oauth/authorize?client_id=" + p.clientID +
		"&scope=" + javaURLEncode(strings.Join(p.scopes, " ")) +
		"&redirect_uri=" + javaURLEncode(callbackURL)
}

func (p *gitHubProvider) callback(ctx context.Context, q url.Values, _ string) (*callbackResult, error) {
	res, err := p.client.do(ctx, http.MethodPost, p.webURL+"/login/oauth/access_token", formType,
		queryString("client_id", p.clientID, "client_secret", p.secret, "code", queryCode(q)),
		header{"Accept", "application/json"})
	if err != nil {
		return nil, err
	}
	data, err := object(res, "token answer")
	if err != nil {
		return nil, err
	}
	if !data.has("scope") {
		return nil, nil
	}
	access, err := data.optString("access_token")
	if err != nil {
		return nil, err
	}
	var refresh *string
	if data.has("refresh_token") {
		if refresh, err = data.optString("refresh_token"); err != nil {
			return nil, err
		}
	}
	return &callbackResult{accessToken: access, refreshToken: refresh, profile: func(ctx context.Context) (*Profile, error) {
		auth := header{"Authorization", "token " + nullStr(access)}
		res, err := p.client.do(ctx, http.MethodGet, p.apiURL+"/user", "", "", auth)
		if err != nil {
			return nil, err
		}
		u, err := object(res, "user")
		if err != nil {
			return nil, err
		}
		prof := &Profile{}
		if u.has("id") {
			if prof.ID, err = u.numberString("id"); err != nil {
				return nil, err
			}
		}
		// As in Java: a "name" key that is null gives no name; login is used only when the key is absent
		if u.has("name") {
			if prof.Name, err = u.reqString("name"); err != nil {
				return nil, err
			}
		} else if u.has("login") {
			if prof.Name, err = u.reqString("login"); err != nil {
				return nil, err
			}
		}
		if u.has("avatar_url") {
			if prof.Avatar, err = u.reqString("avatar_url"); err != nil {
				return nil, err
			}
		}
		res, err = p.client.do(ctx, http.MethodGet, p.apiURL+"/user/emails", "", "", auth)
		if err != nil {
			return nil, err
		}
		emails, ok := res.([]any)
		if !ok {
			return nil, errCoerce{"emails"}
		}
		for _, e := range emails {
			if prof.Mail != nil {
				continue
			}
			eo, err := object(e, "email")
			if err != nil {
				return nil, err
			}
			if prof.Mail, err = eo.reqString("email"); err != nil {
				return nil, err
			}
		}
		return prof, nil
	}}, nil
}

// ---- Twitch -------------------------------------------------------------------------------------------------------

type twitchProvider struct {
	clientID, secret string
	scopes           []string
	idURL            string // https://id.twitch.tv
	apiURL           string // https://api.twitch.tv/helix
	client           *jwsClient
}

func (p *twitchProvider) redirect(callbackURL string) string {
	// force_verify is never set, so it is always "false". The provider's own state was never set either and is left
	// out (it was sent as "null"); the strategy adds the sign-in's state.
	return p.idURL + "/oauth2/authorize?client_id=" + p.clientID + "&response_type=code&scope=" +
		javaURLEncode(strings.Join(p.scopes, " ")) + "&redirect_uri=" + javaURLEncode(callbackURL) +
		"&force_verify=false"
}

func (p *twitchProvider) callback(ctx context.Context, q url.Values, callbackURL string) (*callbackResult, error) {
	res, err := p.client.do(ctx, http.MethodPost, p.idURL+"/oauth2/token", formType,
		queryString("client_id", p.clientID, "client_secret", p.secret, "code", queryCode(q),
			"grant_type", "authorization_code", "redirect_uri", callbackURL),
		header{"Accept", "application/json"})
	if err != nil {
		return nil, err
	}
	data, err := object(res, "token answer")
	if err != nil {
		return nil, err
	}
	if !data.has("scope") {
		return nil, nil
	}
	access, err := data.optString("access_token")
	if err != nil {
		return nil, err
	}
	refresh, err := data.optString("refresh_token")
	if err != nil {
		return nil, err
	}
	return &callbackResult{accessToken: access, refreshToken: refresh, profile: func(ctx context.Context) (*Profile, error) {
		res, err := p.client.do(ctx, http.MethodGet, p.apiURL+"/users", "", "", bearer(access), header{"Client-Id", p.clientID})
		if err != nil {
			return nil, err
		}
		o, err := object(res, "users")
		if err != nil {
			return nil, err
		}
		list, ok := o["data"].([]any)
		if !ok || len(list) == 0 {
			return nil, errNPE
		}
		u, err := object(list[0], "user")
		if err != nil {
			return nil, err
		}
		prof := &Profile{}
		for _, f := range []struct {
			key string
			dst **string
		}{{"id", &prof.ID}, {"login", &prof.Name}, {"profile_image_url", &prof.Avatar}, {"email", &prof.Mail}} {
			if u.has(f.key) {
				if *f.dst, err = u.reqString(f.key); err != nil {
					return nil, err
				}
			}
		}
		return prof, nil
	}}, nil
}

// ---- Custom OAuth2 provider (OAUTH2_OIDC_*) --------------------------------------------------------------------------

// customProvider is the generic provider configured with OAUTH2_OIDC_AUTH_ENDPOINT, _TOKEN_ENDPOINT and
// _USERINFO_ENDPOINT. Despite the variable names it runs the plain OAuth2 flow and reads the userinfo endpoint; the
// ID token isn't used.
type customProvider struct {
	clientID, secret                         string
	authEndpoint, tokenEndpoint, userinfoURL string
	scopes                                   []string
	client                                   *jwsClient
}

func (p *customProvider) redirect(callbackURL string) string {
	return p.authEndpoint + "?response_type=code&client_id=" + javaURLEncode(p.clientID) +
		"&redirect_uri=" + javaURLEncode(callbackURL) +
		"&scope=" + javaURLEncode(strings.Join(p.scopes, " ")) + "&prompt=consent"
}

func (p *customProvider) callback(ctx context.Context, q url.Values, callbackURL string) (*callbackResult, error) {
	res, err := p.client.do(ctx, http.MethodPost, p.tokenEndpoint, formType,
		queryString("client_id", p.clientID, "client_secret", p.secret, "code", queryCode(q),
			"grant_type", "authorization_code", "redirect_uri", callbackURL, "scope", strings.Join(p.scopes, " ")),
		header{"User-Agent", "PastefyOIDCClient/1"})
	if err != nil {
		return nil, err
	}
	data, err := object(res, "token answer")
	if err != nil {
		return nil, err
	}
	access, err := data.optString("access_token")
	if err != nil {
		return nil, err
	}
	refresh, err := data.optString("refresh_token")
	if err != nil {
		return nil, err
	}
	return &callbackResult{accessToken: access, refreshToken: refresh, profile: func(ctx context.Context) (*Profile, error) {
		res, err := p.client.do(ctx, http.MethodGet, p.userinfoURL, "", "", bearer(access), header{"User-Agent", "PastefyOIDCClient/1"})
		if err != nil {
			return nil, err
		}
		d, err := object(res, "userinfo")
		if err != nil {
			return nil, err
		}
		prof := &Profile{}
		if prof.ID, err = d.reqString("sub"); err != nil {
			return nil, err
		}
		if prof.Mail, err = d.reqString("email"); err != nil {
			return nil, err
		}
		if prof.Name, err = d.reqString("name"); err != nil {
			return nil, err
		}
		if d.has("picture") {
			if prof.Avatar, err = d.reqString("picture"); err != nil {
				return nil, err
			}
		}
		return prof, nil
	}}, nil
}

// ---- helpers ------------------------------------------------------------------------------------------------------

func bearer(token *string) header { return header{"Authorization", "Bearer " + nullStr(token)} }

// nullStr is Java's string concatenation of a possibly null String.
func nullStr(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
