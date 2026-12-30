// Package mockidp is a fake identity provider for testing sign-in without the real providers. One HTTPS handler
// answers for every provider host Pastefy talks to, telling them apart by the Host header:
//
//   - accounts.google.com and login.microsoftonline.com (and any other host): OpenID Connect discovery, JWKS and a
//     token endpoint that checks PKCE and returns an RS256 ID token. The code is
//     base64url("nonce|code_challenge|client_id|sub|name|email"), so a test can build it from the authorization URL.
//   - discord.com, github.com/api.github.com, id.twitch.tv/api.twitch.tv, accounts.interaapps.de and /oidc/* on any
//     host (the custom provider): the plain OAuth2 token and profile endpoints. There the code is
//     base64url("id|name|email"); a name of "~" is sent as JSON null, and the code "deny" makes the token
//     endpoint refuse.
//
// It is the Go version of the Java tests' MockIdp.
package mockidp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// MicrosoftConsumersTenant is the tenant ID of personal Microsoft accounts.
const MicrosoftConsumersTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

// Hosts are the provider host names the mock answers for (put them in its certificate).
var Hosts = []string{
	"accounts.google.com", "login.microsoftonline.com", "discord.com", "github.com", "api.github.com",
	"id.twitch.tv", "api.twitch.tv", "accounts.interaapps.de", "idp.mock", "localhost",
}

// IdP is the mock identity provider.
type IdP struct {
	Key *rsa.PrivateKey
	// KID is the key id in the JWKS and ID token headers.
	KID string

	mu       sync.Mutex
	requests []Request
}

// Request is a request the mock received, for assertions.
type Request struct {
	Host, Method, Path string
	Header             http.Header
	Form               url.Values // the parsed form or JSON body
}

// New creates a mock with a fresh 2048-bit RSA signing key.
func New() (*IdP, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return &IdP{Key: k, KID: "mock1"}, nil
}

// Requests returns the requests received so far.
func (m *IdP) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Request(nil), m.requests...)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// EncodeCode builds a code from its parts joined with "|".
func EncodeCode(parts ...string) string { return b64([]byte(strings.Join(parts, "|"))) }

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeHTTP answers every provider endpoint.
func (m *IdP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	body, _ := io.ReadAll(r.Body)
	form := url.Values{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var obj map[string]any
		_ = json.Unmarshal(body, &obj)
		for k, v := range obj {
			if s, ok := v.(string); ok {
				form.Set(k, s)
			} else if v == nil {
				form.Set(k, "<null>")
			}
		}
	} else {
		form, _ = url.ParseQuery(string(body))
	}
	m.mu.Lock()
	m.requests = append(m.requests, Request{Host: host, Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Form: form})
	m.mu.Unlock()

	path := r.URL.Path
	switch {
	case host == "discord.com" && path == "/api/oauth2/token":
		m.plainToken(w, form, map[string]any{})
	case host == "discord.com" && strings.HasSuffix(path, "/api/users/@me"):
		m.plainProfile(w, r, "Bearer ", func(id, name, email string) any {
			return map[string]any{"id": id, "username": nullable(name), "email": email, "avatar": "hash" + id}
		})
	case host == "github.com" && path == "/login/oauth/access_token":
		m.plainToken(w, form, map[string]any{"scope": "read:user,user:email", "token_type": "bearer"})
	case host == "api.github.com" && path == "/user":
		m.plainProfile(w, r, "token ", func(id, name, email string) any {
			return map[string]any{"id": json.Number(id), "login": "login" + id, "name": nullable(name), "avatar_url": "https://avatars.test/" + id}
		})
	case host == "api.github.com" && path == "/user/emails":
		m.plainProfile(w, r, "token ", func(id, name, email string) any {
			return []any{map[string]any{"email": email, "primary": true}, map[string]any{"email": "second@example.com"}}
		})
	case host == "id.twitch.tv" && path == "/oauth2/token":
		m.plainToken(w, form, map[string]any{"scope": []string{"user:read:email"}})
	case host == "api.twitch.tv" && path == "/helix/users":
		m.plainProfile(w, r, "Bearer ", func(id, name, email string) any {
			return map[string]any{"data": []any{map[string]any{"id": id, "login": nullable(name), "email": email, "profile_image_url": "https://twitch.test/" + id}}}
		})
	case host == "accounts.interaapps.de" && path == "/api/v2/authorization/oauth2/access_token":
		if form.Get("code") == "deny" {
			send(w, 200, map[string]any{"success": false})
			return
		}
		m.plainToken(w, form, map[string]any{"success": true, "scope_list": []string{"user:read"}})
	case host == "accounts.interaapps.de" && path == "/api/v2/user":
		m.plainProfile(w, r, "Bearer ", func(id, name, email string) any {
			return map[string]any{"id": json.Number(id), "name": nullable(name), "mail": email, "profile_picture": "https://ia.test/" + id}
		})
	case path == "/oidc/token":
		m.plainToken(w, form, map[string]any{"token_type": "Bearer"})
	case path == "/oidc/userinfo":
		m.plainProfile(w, r, "Bearer ", func(id, name, email string) any {
			return map[string]any{"sub": id, "name": nullable(name), "email": email, "picture": "https://oidc.test/" + id}
		})
	case strings.HasSuffix(path, "/.well-known/openid-configuration"):
		base := "https://" + r.Host
		send(w, 200, map[string]any{
			"issuer": m.issuer(host), "authorization_endpoint": base + "/authorize",
			"token_endpoint": base + "/token", "jwks_uri": base + "/jwks",
		})
	case path == "/jwks":
		pk := m.Key.PublicKey
		send(w, 200, map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "use": "sig", "kid": m.KID,
			"n": b64(pk.N.Bytes()), "e": b64(big.NewInt(int64(pk.E)).Bytes()),
		}}})
	case path == "/token":
		m.oidcToken(w, host, form)
	default:
		send(w, 404, map[string]any{})
	}
}

func nullable(name string) any {
	if name == "~" {
		return nil
	}
	return name
}

func (m *IdP) issuer(host string) string {
	if host == "login.microsoftonline.com" {
		return "https://login.microsoftonline.com/" + MicrosoftConsumersTenant + "/v2.0"
	}
	return "https://accounts.google.com"
}

// plainToken answers a plain OAuth2 token request: the access token carries the code.
func (m *IdP) plainToken(w http.ResponseWriter, form url.Values, extra map[string]any) {
	code := form.Get("code")
	if code == "" || code == "deny" {
		send(w, 400, map[string]any{"error": "invalid_grant"})
		return
	}
	out := map[string]any{"access_token": "at." + code, "refresh_token": "rt." + code}
	for k, v := range extra {
		out[k] = v
	}
	send(w, 200, out)
}

// plainProfile decodes the code from the access token and answers the profile built from it.
func (m *IdP) plainProfile(w http.ResponseWriter, r *http.Request, scheme string, build func(id, name, email string) any) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, scheme+"at.") {
		send(w, 401, map[string]any{"message": "Bad credentials"})
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(auth, scheme+"at."))
	parts := strings.Split(string(raw), "|")
	if err != nil || len(parts) < 3 {
		send(w, 401, map[string]any{"message": "Bad credentials"})
		return
	}
	send(w, 200, build(parts[0], parts[1], parts[2]))
}

// oidcToken checks the PKCE verifier and client and returns a signed ID token.
func (m *IdP) oidcToken(w http.ResponseWriter, host string, form url.Values) {
	raw, err := base64.RawURLEncoding.DecodeString(form.Get("code"))
	c := strings.Split(string(raw), "|")
	if err != nil || len(c) < 6 {
		send(w, 400, map[string]any{"error": "invalid_grant"})
		return
	}
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if b64(sum[:]) != c[1] {
		send(w, 400, map[string]any{"error": "invalid_grant", "error_description": "PKCE verification failed"})
		return
	}
	if c[2] != form.Get("client_id") || form.Get("grant_type") != "authorization_code" || !form.Has("client_secret") {
		send(w, 401, map[string]any{"error": "invalid_client"})
		return
	}
	now := time.Now().Unix()
	claims := map[string]any{
		"iss": m.issuer(host), "aud": c[2], "sub": c[3], "name": c[4], "email": c[5],
		"nonce": c[0], "iat": now, "exp": now + 600,
	}
	if host == "login.microsoftonline.com" {
		claims["tid"] = MicrosoftConsumersTenant
	}
	tok, err := m.Sign(map[string]any{"alg": "RS256", "kid": m.KID, "typ": "JWT"}, claims)
	if err != nil {
		send(w, 500, map[string]any{})
		return
	}
	// A long access token, to check that OIDC provider tokens aren't stored
	send(w, 200, map[string]any{"access_token": strings.Repeat("x", 1500), "token_type": "Bearer", "id_token": tok})
}

// Sign builds an RS256 JWT with the mock's key.
func (m *IdP) Sign(header, claims map[string]any) (string, error) {
	return SignWith(m.Key, header, claims)
}

// SignWith builds an RS256 JWT with the given key.
func SignWith(key *rsa.PrivateKey, header, claims map[string]any) (string, error) {
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	si := b64(h) + "." + b64(c)
	digest := sha256.Sum256([]byte(si))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return si + "." + b64(sig), nil
}

// Certificate makes a self-signed certificate (usable as its own CA) for the hosts and 127.0.0.0/8 addresses.
func Certificate(hosts []string, ips ...net.IP) (tls.Certificate, []byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "Pastefy mock IdP"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              hosts,
		IPAddresses:           append([]net.IP{net.ParseIP("127.0.0.1")}, ips...),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	return cert, certPEM, err
}
