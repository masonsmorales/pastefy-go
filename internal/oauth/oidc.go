package oauth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	oidcHTTPTimeout     = 10 * time.Second
	clockSkewSeconds    = 120
	metadataTTLSeconds  = 6 * 60 * 60
	jwksMinRefreshSecs  = 5 * 60
	maxProviderResponse = 2 << 20 // provider answers are small; cap what is read
	oidcUserAgent       = "PastefyOIDCClient/2"
)

// OIDCError is an OIDC login that can't be completed safely. Its message is logged, never shown to the browser.
type OIDCError struct{ Msg string }

func (e *OIDCError) Error() string { return e.Msg }

func oidcErr(format string, args ...any) error { return &OIDCError{Msg: fmt.Sprintf(format, args...)} }

// OIDCProvider is an OpenID Connect authorization-code provider with the protections the flow supports:
//   - PKCE (RFC 7636) with an S256 code challenge
//   - a single-use state parameter bound to the browser by an HttpOnly cookie (see loginFlow)
//   - a nonce, checked against the ID token
//   - the ID token signature verified against the provider's published JWKS (RS256 only), plus iss, aud, azp, exp,
//     iat and nbf checks
//
// Endpoints come from the provider's discovery document. Provider access and refresh tokens are not kept.
type OIDCProvider struct {
	clientID     string
	clientSecret string
	discoveryURL string
	scopes       []string
	// extraParams are added to the authorization request, e.g. prompt=select_account.
	extraParams []param
	// validIssuer checks the ID token's iss claim; nil means an exact match with the discovery document's issuer.
	validIssuer func(ctx context.Context, p *OIDCProvider, iss *string, claims jsonObject) (bool, error)

	client *http.Client
	now    func() time.Time

	mu                sync.Mutex
	metadata          jsonObject
	metadataFetchedAt int64

	jwksMu        sync.Mutex
	jwks          map[string]*rsa.PublicKey
	jwksFetchedAt int64
}

// newOIDCProvider checks the client credentials like the Java constructor (a missing id or secret stops startup).
func newOIDCProvider(clientID, clientSecret, discoveryURL string) (*OIDCProvider, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, errors.New("OIDC client id is required")
	}
	if strings.TrimSpace(clientSecret) == "" {
		return nil, errors.New("OIDC client secret is required for " + clientID)
	}
	return &OIDCProvider{
		clientID:     clientID,
		clientSecret: clientSecret,
		discoveryURL: discoveryURL,
		scopes:       []string{"openid", "email", "profile"},
		client:       oidcHTTPClient(),
		now:          time.Now,
		jwks:         map[string]*rsa.PublicKey{},
	}, nil
}

// oidcHTTPClient follows no redirects and gives up after 10 seconds, like the Java client.
func oidcHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       oidcHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// pendingAuthorization is the server-side record of an in-flight OIDC login, keyed by state. Single use, short lived.
type pendingAuthorization struct {
	provider     string
	state        string
	nonce        string
	codeVerifier string
	// browserBinding goes into an HttpOnly cookie; only its SHA-256 is kept.
	browserBinding     string
	browserBindingHash [32]byte
	authorizationURL   string
	createdAt          time.Time
}

// begin builds the authorization request with fresh state, nonce, PKCE verifier and browser binding.
func (p *OIDCProvider) begin(ctx context.Context, providerName, callbackURL string) (*pendingAuthorization, error) {
	state, nonce := randomToken(32), randomToken(32)
	codeVerifier := randomToken(48) // 64 chars, within RFC 7636's 43-128
	binding := randomToken(32)
	challenge := sha256.Sum256([]byte(codeVerifier))

	params := []param{
		{"response_type", "code"},
		{"client_id", p.clientID},
		{"redirect_uri", callbackURL},
		{"scope", strings.Join(p.scopes, " ")},
		{"state", state},
		{"nonce", nonce},
		{"code_challenge", base64URL(challenge[:])},
		{"code_challenge_method", "S256"},
	}
	params = append(params, p.extraParams...)

	meta, err := p.getMetadata(ctx)
	if err != nil {
		return nil, err
	}
	authEndpoint, err := asPrimitiveString(meta["authorization_endpoint"], "authorization_endpoint")
	if err != nil {
		return nil, err
	}
	sep := "?"
	if strings.Contains(authEndpoint, "?") {
		sep = "&"
	}
	return &pendingAuthorization{
		provider:           providerName,
		state:              state,
		nonce:              nonce,
		codeVerifier:       codeVerifier,
		browserBinding:     binding,
		browserBindingHash: sha256.Sum256([]byte(binding)),
		authorizationURL:   authEndpoint + sep + formEncode(params),
		createdAt:          p.now(),
	}, nil
}

// complete exchanges the code (with the PKCE verifier), verifies the ID token and builds the profile.
func (p *OIDCProvider) complete(ctx context.Context, code, callbackURL string, pending *pendingAuthorization) (*Profile, error) {
	if strings.TrimSpace(code) == "" {
		return nil, oidcErr("Missing authorization code")
	}
	meta, err := p.getMetadata(ctx)
	if err != nil {
		return nil, err
	}
	tokenEndpoint, err := asPrimitiveString(meta["token_endpoint"], "token_endpoint")
	if err != nil {
		return nil, err
	}
	tokenResponse, err := p.postForm(ctx, tokenEndpoint, []param{
		{"grant_type", "authorization_code"},
		{"code", code},
		{"redirect_uri", callbackURL},
		{"client_id", p.clientID},
		{"client_secret", p.clientSecret},
		{"code_verifier", pending.codeVerifier},
	})
	if err != nil {
		return nil, err
	}
	if !tokenResponse.has("id_token") {
		return nil, oidcErr("Token response has no id_token")
	}
	idToken, err := asPrimitiveString(tokenResponse["id_token"], "id_token")
	if err != nil {
		return nil, err
	}
	claims, err := p.verifyIDToken(ctx, idToken, &pending.nonce)
	if err != nil {
		return nil, err
	}

	profile := &Profile{
		ID:     claims.gsonString("sub"),
		Mail:   claims.gsonString("email"),
		Name:   claims.gsonString("name"),
		Avatar: claims.gsonString("picture"),
	}

	// Some providers leave name/email out of the ID token; fill gaps from userinfo (same sub only).
	if (profile.Mail == nil || profile.Name == nil) && meta.has("userinfo_endpoint") && tokenResponse.has("access_token") {
		p.enrichFromUserinfo(ctx, meta, tokenResponse, profile)
	}

	if profile.Name == nil || strings.TrimSpace(*profile.Name) == "" {
		name := "user"
		if profile.Mail != nil && strings.Contains(*profile.Mail, "@") {
			name = (*profile.Mail)[:strings.Index(*profile.Mail, "@")]
		}
		profile.Name = &name
	}
	// Provider tokens are not stored: Pastefy only needs the identity.
	return profile, nil
}

// enrichFromUserinfo is optional: any failure leaves the profile as it is.
func (p *OIDCProvider) enrichFromUserinfo(ctx context.Context, meta, tokenResponse jsonObject, profile *Profile) {
	endpoint, err := asPrimitiveString(meta["userinfo_endpoint"], "userinfo_endpoint")
	if err != nil {
		return
	}
	accessToken, err := asPrimitiveString(tokenResponse["access_token"], "access_token")
	if err != nil {
		return
	}
	info, err := p.getJSON(ctx, endpoint, accessToken)
	if err != nil {
		return
	}
	if sub := info.gsonString("sub"); sub != nil && *profile.ID == *sub {
		if profile.Mail == nil {
			profile.Mail = info.gsonString("email")
		}
		if profile.Name == nil {
			profile.Name = info.gsonString("name")
		}
		if profile.Avatar == nil {
			profile.Avatar = info.gsonString("picture")
		}
	}
}

// verifyIDToken checks the signature and claims and returns the claims. An *OIDCError rejects the login; any other
// error is a malformed answer the Java server also failed on with a 500.
func (p *OIDCProvider) verifyIDToken(ctx context.Context, idToken string, expectedNonce *string) (jsonObject, error) {
	parts := javaSplitDot(idToken)
	if len(parts) != 3 {
		return nil, oidcErr("Malformed ID token")
	}
	headerJSON, err := base64URLDecode(parts[0])
	if err != nil {
		return nil, err
	}
	claimsJSON, err := base64URLDecode(parts[1])
	if err != nil {
		return nil, err
	}
	header, err := parseObject(headerJSON)
	if err != nil {
		return nil, err
	}
	claims, err := parseObject(claimsJSON)
	if err != nil {
		return nil, err
	}

	if alg := header.gsonString("alg"); alg == nil || *alg != "RS256" {
		return nil, oidcErr("Unsupported ID token algorithm")
	}

	key, err := p.signingKey(ctx, header.gsonString("kid"))
	if err != nil {
		return nil, err
	}
	sig, err := base64URLDecode(parts[2])
	if err != nil {
		return nil, oidcErr("Could not verify ID token signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil {
		return nil, oidcErr("Invalid ID token signature")
	}

	check := p.validIssuer
	if check == nil {
		check = exactIssuer
	}
	ok, err := check(ctx, p, claims.gsonString("iss"), claims)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, oidcErr("Unexpected ID token issuer")
	}

	aud, hasAud := claims["aud"]
	audOK, audCount := false, 0
	if list, isList := aud.([]any); isList {
		for _, a := range list {
			audCount++
			s, err := asPrimitiveString(a, "aud")
			if err != nil {
				return nil, err
			}
			if s == p.clientID {
				audOK = true
			}
		}
	} else if hasAud {
		audCount = 1
		s, err := asPrimitiveString(aud, "aud")
		if err != nil {
			return nil, err
		}
		audOK = s == p.clientID
	}
	if !audOK {
		return nil, oidcErr("ID token audience mismatch")
	}
	if audCount > 1 && claims.has("azp") {
		if azp := claims.gsonString("azp"); azp == nil || *azp != p.clientID {
			return nil, oidcErr("ID token azp mismatch")
		}
	}

	now := p.now().Unix()
	if !claims.has("exp") {
		return nil, oidcErr("ID token expired")
	}
	exp, err := asLong(claims["exp"], "exp")
	if err != nil {
		return nil, err
	}
	if exp+clockSkewSeconds < now {
		return nil, oidcErr("ID token expired")
	}
	if claims.has("iat") {
		iat, err := asLong(claims["iat"], "iat")
		if err != nil {
			return nil, err
		}
		if iat-clockSkewSeconds > now {
			return nil, oidcErr("ID token issued in the future")
		}
	}
	if claims.has("nbf") {
		nbf, err := asLong(claims["nbf"], "nbf")
		if err != nil {
			return nil, err
		}
		if nbf-clockSkewSeconds > now {
			return nil, oidcErr("ID token not yet valid")
		}
	}

	// Java compared against String.valueOf(nonce), so a missing nonce reads as "null"
	got := "null"
	if n := claims.gsonString("nonce"); n != nil {
		got = *n
	}
	if expectedNonce == nil || subtle.ConstantTimeCompare([]byte(*expectedNonce), []byte(got)) != 1 {
		return nil, oidcErr("ID token nonce mismatch")
	}

	if sub := claims.gsonString("sub"); sub == nil || strings.TrimSpace(*sub) == "" {
		return nil, oidcErr("ID token has no subject")
	}
	return claims, nil
}

// exactIssuer is the default issuer check: an exact match with the discovery document's issuer.
func exactIssuer(ctx context.Context, p *OIDCProvider, iss *string, _ jsonObject) (bool, error) {
	meta, err := p.getMetadata(ctx)
	if err != nil {
		return false, err
	}
	expected, err := asPrimitiveString(meta["issuer"], "issuer")
	if err != nil {
		return false, err
	}
	return iss != nil && *iss == expected, nil
}

// getMetadata returns the discovery document, fetched at most every 6 hours.
func (p *OIDCProvider) getMetadata(ctx context.Context) (jsonObject, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now().Unix()
	if p.metadata == nil || now-p.metadataFetchedAt > metadataTTLSeconds {
		fetched, err := p.getJSON(ctx, p.discoveryURL, "")
		if err != nil {
			return nil, err
		}
		for _, required := range []string{"issuer", "authorization_endpoint", "token_endpoint", "jwks_uri"} {
			if !fetched.has(required) {
				return nil, oidcErr("Discovery document missing %s", required)
			}
		}
		p.metadata = fetched
		p.metadataFetchedAt = now
	}
	return p.metadata, nil
}

// signingKey finds the RSA key by kid, refreshing the JWKS at most every 5 minutes for an unknown kid. Without a
// kid, the only key is used when there is exactly one.
func (p *OIDCProvider) signingKey(ctx context.Context, kid *string) (*rsa.PublicKey, error) {
	p.jwksMu.Lock()
	defer p.jwksMu.Unlock()
	var key *rsa.PublicKey
	if kid != nil {
		key = p.jwks[*kid]
	}
	if key == nil {
		now := p.now().Unix()
		if len(p.jwks) == 0 || now-p.jwksFetchedAt > jwksMinRefreshSecs {
			if err := p.refreshJWKS(ctx); err != nil {
				return nil, err
			}
		}
		if kid == nil {
			if len(p.jwks) == 1 {
				for _, k := range p.jwks {
					key = k
				}
			}
		} else {
			key = p.jwks[*kid]
		}
	}
	if key == nil {
		return nil, oidcErr("Unknown ID token signing key")
	}
	return key, nil
}

// refreshJWKS loads the RSA signing keys (kty RSA, with n, e and kid, use absent or "sig").
func (p *OIDCProvider) refreshJWKS(ctx context.Context) error {
	meta, err := p.getMetadata(ctx)
	if err != nil {
		return err
	}
	jwksURI, err := asPrimitiveString(meta["jwks_uri"], "jwks_uri")
	if err != nil {
		return err
	}
	doc, err := p.getJSON(ctx, jwksURI, "")
	if err != nil {
		return err
	}
	fresh := map[string]*rsa.PublicKey{}
	if raw, ok := doc["keys"]; ok && raw != nil {
		keys, ok := raw.([]any)
		if !ok {
			return errCoerce{"keys"}
		}
		for _, el := range keys {
			m, ok := el.(map[string]any)
			if !ok {
				return errCoerce{"keys"}
			}
			k := jsonObject(m)
			if kty := k.gsonString("kty"); kty == nil || *kty != "RSA" || !k.has("n") || !k.has("e") || !k.has("kid") {
				continue
			}
			if k.has("use") {
				if use := k.gsonString("use"); use == nil || *use != "sig" {
					continue
				}
			}
			n, e, kid := k.gsonString("n"), k.gsonString("e"), k.gsonString("kid")
			if n == nil || e == nil || kid == nil {
				continue
			}
			nb, err1 := base64URLDecode(*n)
			eb, err2 := base64URLDecode(*e)
			if err1 != nil || err2 != nil || len(nb) == 0 {
				continue
			}
			exp := new(big.Int).SetBytes(eb)
			if !exp.IsInt64() || exp.Int64() < 2 || exp.Int64() > 1<<31-1 {
				continue
			}
			fresh[*kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(exp.Int64())}
		}
	}
	p.jwks = fresh
	p.jwksFetchedAt = p.now().Unix()
	return nil
}

// getJSON fetches a JSON object over https, with a bearer token when given.
func (p *OIDCProvider) getJSON(ctx context.Context, endpoint, bearer string) (jsonObject, error) {
	if err := requireHTTPS(endpoint); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, oidcErr("Request to %s failed: %s", hostOf(endpoint), "IllegalArgumentException")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", oidcUserAgent)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return p.send(req)
}

// postForm posts a form over https and reads a JSON object.
func (p *OIDCProvider) postForm(ctx context.Context, endpoint string, form []param) (jsonObject, error) {
	if err := requireHTTPS(endpoint); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formEncode(form)))
	if err != nil {
		return nil, oidcErr("Request to %s failed: %s", hostOf(endpoint), "IllegalArgumentException")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", oidcUserAgent)
	return p.send(req)
}

// send runs the request; anything but a 2xx answer with a JSON object is an *OIDCError naming only the host.
func (p *OIDCProvider) send(req *http.Request) (jsonObject, error) {
	host := req.URL.Hostname()
	res, err := p.client.Do(req)
	if err != nil {
		return nil, oidcErr("Request to %s failed: %s", host, errKind(err))
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxProviderResponse))
	if res.StatusCode/100 != 2 {
		return nil, oidcErr("HTTP %d from %s", res.StatusCode, host)
	}
	if err != nil {
		return nil, oidcErr("Request to %s failed: %s", host, errKind(err))
	}
	o, err := parseObject(body)
	if err != nil {
		return nil, oidcErr("Request to %s failed: %s", host, "JsonParseException")
	}
	return o, nil
}

// errKind names the kind of a transport error without its text (which can hold a URL).
func errKind(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Timeout() {
		return "HttpTimeoutException"
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "dial" {
		return "ConnectException"
	}
	return "IOException"
}

func requireHTTPS(endpoint string) error {
	if !strings.HasPrefix(endpoint, "https://") {
		return oidcErr("OIDC endpoints must use https")
	}
	return nil
}

func hostOf(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Hostname()
	}
	return ""
}

// randomToken returns n random bytes as base64url without padding.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64URL(b)
}
