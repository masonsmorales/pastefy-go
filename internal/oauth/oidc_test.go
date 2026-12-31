package oauth

// Port of the Java OidcSelfTest (the OIDC part; password hashing is tested in the auth package).

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/oauth/mockidp"
)

const testClient = "client-123"

var goodKey, otherKey = mustKey(), mustKey()

func mustKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// idpServer serves a discovery document with the given issuer and a JWKS with goodKey as "k1".
func idpServer(t *testing.T, issuer string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "jwks") {
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
				"kty": "RSA", "kid": "k1", "use": "sig",
				"n": base64URL(goodKey.N.Bytes()), "e": base64URL(big.NewInt(int64(goodKey.E)).Bytes()),
			}}})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": "https://idp.test/authorize",
			"token_endpoint": "https://idp.test/token", "jwks_uri": "https://" + r.Host + "/jwks",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// pointAt makes the provider read its discovery document from srv.
func pointAt(p *OIDCProvider, srv *httptest.Server) *OIDCProvider {
	p.discoveryURL = srv.URL + "/.well-known/openid-configuration"
	p.client = srv.Client()
	return p
}

func testProvider(t *testing.T, issuer string) *OIDCProvider {
	p, err := newOIDCProvider(testClient, "secret", "")
	if err != nil {
		t.Fatal(err)
	}
	return pointAt(p, idpServer(t, issuer))
}

func token(t *testing.T, alg string, kid string, signer *rsa.PrivateKey, mutate func(map[string]any)) string {
	t.Helper()
	h := map[string]any{"alg": alg, "typ": "JWT"}
	if kid != "" {
		h["kid"] = kid
	}
	now := time.Now().Unix()
	c := map[string]any{
		"iss": "https://issuer.test", "aud": testClient, "sub": "user-1", "iat": now, "exp": now + 300,
		"nonce": "n-1", "email": "u@example.com", "name": "Test User",
	}
	mutate(c)
	if signer == nil {
		hb, _ := json.Marshal(h)
		cb, _ := json.Marshal(c)
		return base64URL(hb) + "." + base64URL(cb) + "."
	}
	tok, err := mockidp.SignWith(signer, h, c)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func accepts(p *OIDCProvider, tok, nonce string) bool {
	_, err := p.verifyIDToken(context.Background(), tok, &nonce)
	return err == nil
}

func none(map[string]any) {}

func tamper(tok string) string {
	p := strings.Split(tok, ".")
	body, _ := base64.RawURLEncoding.DecodeString(p[1])
	return p[0] + "." + base64URL([]byte(strings.ReplaceAll(string(body), "user-1", "admin-1"))) + "." + p[2]
}

func TestIDTokenVerification(t *testing.T) {
	p := testProvider(t, "https://issuer.test")
	now := time.Now().Unix()
	cases := []struct {
		name string
		tok  string
		want bool
	}{
		{"valid ID token accepted", token(t, "RS256", "k1", goodKey, none), true},
		{"missing nonce rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { delete(c, "nonce") }), false},
		{"wrong audience rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["aud"] = "someone-else" }), false},
		{"wrong issuer rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["iss"] = "https://evil.test" }), false},
		{"expired token rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["exp"] = now - 3600 }), false},
		{"expiry within clock skew accepted", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["exp"] = now - 60 }), true},
		{"future iat rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["iat"] = now + 3600 }), false},
		{"future nbf rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["nbf"] = now + 3600 }), false},
		{"missing exp rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { delete(c, "exp") }), false},
		{"alg=none rejected", token(t, "none", "k1", nil, none), false},
		{"alg=HS256 rejected", token(t, "HS256", "k1", goodKey, none), false},
		{"signature from another key rejected", token(t, "RS256", "k1", otherKey, none), false},
		{"unknown kid rejected", token(t, "RS256", "k9", goodKey, none), false},
		{"no kid with a single key accepted", token(t, "RS256", "", goodKey, none), true},
		{"tampered payload rejected", tamper(token(t, "RS256", "k1", goodKey, none)), false},
		{"multi-aud with foreign azp rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) {
			c["aud"] = []string{testClient, "x"}
			c["azp"] = "x"
		}), false},
		{"multi-aud with our azp accepted", token(t, "RS256", "k1", goodKey, func(c map[string]any) {
			c["aud"] = []string{testClient, "x"}
			c["azp"] = testClient
		}), true},
		{"multi-aud without our client rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["aud"] = []string{"a", "b"} }), false},
		{"missing sub rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { delete(c, "sub") }), false},
		{"blank sub rejected", token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["sub"] = "  " }), false},
		{"two-part token rejected", "a.b", false},
		{"trailing dot rejected", "a.b.", false},
	}
	for _, tc := range cases {
		if got := accepts(p, tc.tok, "n-1"); got != tc.want {
			t.Errorf("%s: accepted=%v, want %v", tc.name, got, tc.want)
		}
	}
	if accepts(p, token(t, "RS256", "k1", goodKey, none), "n-2") {
		t.Error("wrong nonce accepted")
	}
}

func TestIDTokenErrorKinds(t *testing.T) {
	p := testProvider(t, "https://issuer.test")
	nonce := "n-1"
	// A rejected token is an *OIDCError (400); a malformed one is another error (the Java server answered 500)
	_, err := p.verifyIDToken(context.Background(), token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["aud"] = "x" }), &nonce)
	if _, ok := err.(*OIDCError); !ok {
		t.Fatalf("audience mismatch: got %T %v", err, err)
	}
	_, err = p.verifyIDToken(context.Background(), "!!!.e30.sig", &nonce)
	if _, ok := err.(*OIDCError); ok || err == nil {
		t.Fatalf("undecodable header: got %T %v", err, err)
	}
	_, err = p.verifyIDToken(context.Background(), token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["exp"] = map[string]any{} }), &nonce)
	if _, ok := err.(*OIDCError); ok || err == nil {
		t.Fatalf("object exp: got %T %v", err, err)
	}
	// Gson's getAsLong parses numeric strings
	if !accepts(p, token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["exp"] = "99999999999" }), "n-1") {
		t.Fatal("string exp not accepted")
	}
}

func TestAuthorizationRequest(t *testing.T) {
	p := testProvider(t, "https://issuer.test")
	pa, err := p.begin(context.Background(), "test", "https://app.test/cb")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pa.authorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	sum := sha256.Sum256([]byte(pa.codeVerifier))
	if base64URL(sum[:]) != q.Get("code_challenge") || q.Get("code_challenge_method") != "S256" {
		t.Error("PKCE S256 challenge doesn't match the verifier")
	}
	if l := len(pa.codeVerifier); l < 43 || l > 128 {
		t.Errorf("verifier length %d outside RFC 7636 (43-128)", l)
	}
	if q.Get("state") != pa.state || q.Get("nonce") != pa.nonce || pa.state == pa.nonce || len(pa.state) < 40 {
		t.Error("state and nonce not present and distinct")
	}
	want := "https://idp.test/authorize?response_type=code&client_id=client-123&redirect_uri=https%3A%2F%2Fapp.test%2Fcb&scope=openid+email+profile&state="
	if !strings.HasPrefix(pa.authorizationURL, want) {
		t.Errorf("authorization URL %q doesn't start with %q", pa.authorizationURL, want)
	}
	pb, _ := p.begin(context.Background(), "test", "x")
	if pb.state == pa.state {
		t.Error("two logins got the same state")
	}
}

func TestGoogleIssuers(t *testing.T) {
	g, err := newGoogleProvider(testClient, "s")
	if err != nil {
		t.Fatal(err)
	}
	pointAt(g, idpServer(t, "https://accounts.google.com"))
	for iss, want := range map[string]bool{"https://accounts.google.com": true, "accounts.google.com": true, "https://issuer.test": false} {
		if got := accepts(g, token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["iss"] = iss }), "n-1"); got != want {
			t.Errorf("google issuer %s: accepted=%v, want %v", iss, got, want)
		}
	}
	pa, _ := g.begin(context.Background(), "google", "https://app.test/cb")
	if !strings.HasSuffix(pa.authorizationURL, "&code_challenge_method=S256&prompt=select_account") {
		t.Errorf("google authorization URL lacks prompt=select_account at the end: %s", pa.authorizationURL)
	}
}

func TestMicrosoftIssuers(t *testing.T) {
	msa := "https://login.microsoftonline.com/9188040d-6c67-4c5b-b112-36a304b66dad/v2.0"
	mc, err := newMicrosoftProvider(testClient, "s", "consumers")
	if err != nil {
		t.Fatal(err)
	}
	if mc.discoveryURL != "https://login.microsoftonline.com/consumers/v2.0/.well-known/openid-configuration" {
		t.Errorf("consumers discovery URL %s", mc.discoveryURL)
	}
	pointAt(mc, idpServer(t, msa))
	if !accepts(mc, token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["iss"] = msa }), "n-1") {
		t.Error("microsoft consumers: personal-account issuer rejected")
	}
	if accepts(mc, token(t, "RS256", "k1", goodKey, func(c map[string]any) {
		c["iss"] = "https://login.microsoftonline.com/11111111-1111-1111-1111-111111111111/v2.0"
	}), "n-1") {
		t.Error("microsoft consumers: work tenant issuer accepted")
	}

	common, _ := newMicrosoftProvider(testClient, "s", "common")
	pointAt(common, idpServer(t, "https://login.microsoftonline.com/{tenantid}/v2.0"))
	t2 := "22222222-2222-2222-2222-222222222222"
	if !accepts(common, token(t, "RS256", "k1", goodKey, func(c map[string]any) {
		c["tid"] = t2
		c["iss"] = "https://login.microsoftonline.com/" + t2 + "/v2.0"
	}), "n-1") {
		t.Error("microsoft common: issuer matching the signed tid rejected")
	}
	if accepts(common, token(t, "RS256", "k1", goodKey, func(c map[string]any) { c["tid"] = t2; c["iss"] = msa }), "n-1") {
		t.Error("microsoft common: issuer not matching tid accepted")
	}
	if accepts(common, token(t, "RS256", "k1", goodKey, func(c map[string]any) {
		c["tid"] = "not-a-guid"
		c["iss"] = "https://login.microsoftonline.com/not-a-guid/v2.0"
	}), "n-1") {
		t.Error("microsoft common: non-GUID tid accepted")
	}

	if _, err := newMicrosoftProvider(testClient, "s", "evil/../x"); err == nil {
		t.Error("microsoft: invalid tenant value accepted")
	}
	blank, _ := newMicrosoftProvider(testClient, "s", "  ")
	if !strings.Contains(blank.discoveryURL, "/consumers/") {
		t.Error("blank tenant doesn't default to consumers")
	}
}

func TestProviderCredentialsRequired(t *testing.T) {
	if _, err := newGoogleProvider("id", " "); err == nil || err.Error() != "OIDC client secret is required for id" {
		t.Errorf("missing secret: %v", err)
	}
	if _, err := newGoogleProvider("", "s"); err == nil {
		t.Error("missing client id accepted")
	}
}

func TestEndpointsMustUseHTTPS(t *testing.T) {
	p, _ := newOIDCProvider(testClient, "s", "http://idp.test/.well-known/openid-configuration")
	_, err := p.begin(context.Background(), "x", "cb")
	if oe, ok := err.(*OIDCError); !ok || oe.Msg != "OIDC endpoints must use https" {
		t.Fatalf("got %v", err)
	}
}

func TestJavaHelpers(t *testing.T) {
	if got := javaURLEncode("a b*~/é"); got != "a+b*%7E%2F%C3%A9" {
		t.Errorf("javaURLEncode: %s", got)
	}
	if got := javaSplitDot("a.b.."); len(got) != 2 {
		t.Errorf("javaSplitDot: %v", got)
	}
	for in, want := range map[string]string{"12345": "12345", "1.5": "1.5", "2.0": "2.0", "1e3": ""} {
		got, err := javaNumberString(json.Number(in))
		if want == "" {
			if err == nil {
				t.Errorf("javaNumberString(%s) should fail", in)
			}
			continue
		}
		if got != want {
			t.Errorf("javaNumberString(%s) = %s, want %s", in, got, want)
		}
	}
	if v, ok := readCookie("a=1; pastefy_oidc_google=xyz=; b=2", "pastefy_oidc_google"); !ok || v != "xyz=" {
		t.Errorf("readCookie: %q %v", v, ok)
	}
	if _, ok := readCookie("xpastefy_remember=1", "pastefy_remember"); ok {
		t.Error("readCookie matched a longer name")
	}
	if got := sanitize("access_denied<script>" + strings.Repeat("a", 80)); len(got) != 64 || strings.ContainsAny(got, "<>") {
		t.Errorf("sanitize: %q", got)
	}
}
