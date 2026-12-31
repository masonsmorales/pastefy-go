package oauth

import (
	"crypto/subtle"
	"io"
	"net/http"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// iaeaRequest is the body of POST /api/v2/auth/iaea (InteraApps external access).
type iaeaRequest struct {
	Provider     *string  `json:"provider"`
	AppID        *string  `json:"app_id"`
	AppSecret    *string  `json:"app_secret"`
	Scope        *string  `json:"scope"`
	ScopeList    []string `json:"scope_list"`
	AppScopeList []string `json:"app_scope_list"`
	UserID       *string  `json:"user_id"`
}

// iaeaHandler lets the InteraApps accounts service create an access token for one of its users who has signed in
// to Pastefy with InteraApps. It answers the new key as plain text.
func iaeaHandler(a *app.App, s *Strategy) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var req iaeaRequest
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if !s.Has("interaapps") {
			return nil, httpx.NotFound()
		}
		id, idSet := a.Cfg.Lookup("oauth2.interaapps.id")
		secret, secretSet := a.Cfg.Lookup("oauth2.interaapps.secret")
		if !idSet || !secretSet || !equalPtr(id, req.AppID) || !equalPtr(secret, req.AppSecret) {
			return nil, httpx.Authentication()
		}
		if req.UserID == nil {
			return nil, httpx.NotFound()
		}
		users := a.Store.Users("WHERE `auth_id` = ? AND `auth_provider` = ? LIMIT 1", *req.UserID, "INTERAAPPS")
		if len(users) == 0 {
			return nil, httpx.NotFound()
		}
		if req.AppScopeList == nil {
			// The Java controller iterated the missing list
			return nil, &httpx.Error{Status: 500, Name: "NullPointerException"}
		}
		key := store.NewAuthKey(users[0].ID, store.AuthKeyAccessToken)
		for _, scope := range req.AppScopeList {
			key.AddScope(scope)
		}
		if err := a.Store.SaveAuthKey(key); err != nil {
			return nil, err
		}
		// The Java server wrote the key with no Content-Type; a nil header stops net/http from adding one
		c.W.Header()["Content-Type"] = nil
		c.W.WriteHeader(http.StatusOK)
		io.WriteString(c.W, *key.Key)
		c.MarkWritten()
		return nil, nil
	}
}

// equalPtr compares a configured value with a request value in constant time; a missing request value never matches.
func equalPtr(want string, got *string) bool {
	return got != nil && subtle.ConstantTimeCompare([]byte(want), []byte(*got)) == 1
}
