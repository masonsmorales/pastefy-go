package oauth

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
)

const (
	// signInCodeTTL is how long a sign-in code works.
	signInCodeTTL = 60 * time.Second
	// maxSignInCodes bounds the codes kept in memory; when it is reached the oldest code is dropped.
	maxSignInCodes = 10_000
)

// signInCodes are single-use codes that carry a new session from a provider's callback to the browser (Java:
// SignInCodes).
//
// The callback used to redirect to /auth?key=<session key>, which put the session key in browser history and in any
// proxy or server access log. Now it redirects to /auth?code=<code>; the page trades the code for the key with
// POST /api/v2/auth/exchange. A code works once and only for 60 seconds, so a logged copy is useless.
//
// Codes live in memory, so a multi-instance deployment needs sticky sessions (as for pending OIDC logins).
type signInCodes struct {
	mu    sync.Mutex
	codes map[string]signInCode
	max   int
	now   func() time.Time
}

type signInCode struct {
	sessionKey string
	expiresAt  time.Time
}

func newSignInCodes() *signInCodes {
	return &signInCodes{codes: map[string]signInCode{}, max: maxSignInCodes, now: time.Now}
}

// issue stores a new code for the session key and returns it.
func (s *signInCodes) issue(sessionKey string) string {
	code := randomToken(32)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, e := range s.codes {
		if !e.expiresAt.After(now) {
			delete(s.codes, k)
		}
	}
	for len(s.codes) >= s.max {
		s.dropOldest()
	}
	s.codes[code] = signInCode{sessionKey: sessionKey, expiresAt: now.Add(signInCodeTTL)}
	return code
}

// dropOldest removes the code that expires first; the caller holds s.mu.
func (s *signInCodes) dropOldest() {
	var oldest string
	var at time.Time
	for k, e := range s.codes {
		if oldest == "" || e.expiresAt.Before(at) {
			oldest, at = k, e.expiresAt
		}
	}
	delete(s.codes, oldest)
}

// redeem returns the session key and forgets the code, or false when the code is unknown, used or expired.
func (s *signInCodes) redeem(code string) (string, bool) {
	if code == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.codes[code]
	delete(s.codes, code)
	if !ok || !e.expiresAt.After(s.now()) {
		return "", false
	}
	return e.sessionKey, true
}

// len is the number of codes kept (expired ones included until the next issue).
func (s *signInCodes) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.codes)
}

// exchangeResponse is the body of a successful POST /api/v2/auth/exchange (Java: SessionController.ExchangeResponse).
type exchangeResponse struct {
	Success bool   `json:"success"`
	Key     string `json:"key"`
}

// exchangeHandler is POST /api/v2/auth/exchange {"code"}: it trades the single-use code from a provider sign-in for
// the session key. An unknown, used or expired code is a 400.
func exchangeHandler(codes *signInCodes) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var body map[string]json.RawMessage
		if err := c.Bind(&body); err != nil {
			return nil, err
		}
		key, ok := codes.redeem(codeField(body["code"]))
		if !ok {
			return nil, httpx.Errorf(400, "This sign-in link has expired or was already used. Please sign in again.")
		}
		c.SetHeader("Cache-Control", "no-store")
		return exchangeResponse{Success: true, Key: key}, nil
	}
}

// codeField is the "code" field as a string; anything that isn't a JSON string (missing, null, a number, an object)
// can't be a code and reads as "".
func codeField(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}
