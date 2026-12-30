package api

import (
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// createAuthKeyResponse is POST /api/v2/user/keys.
type createAuthKeyResponse struct {
	Success bool    `json:"success"`
	Key     *string `json:"key,omitempty"`
}

// addKey is POST /api/v2/user/keys: makes a new API key for the user.
func (h *handlers) addKey(c *httpx.Ctx) (any, error) {
	if err := permit(c, "authkeys:create"); err != nil {
		return nil, err
	}
	r := &createAuthKeyResponse{}
	// As in the Java server, the new key takes the user of the user's newest key (always the user themselves)
	var newest store.AuthKey
	if err := h.a.DB.Get(&newest, "SELECT * FROM `pastefy_auth_keys` WHERE `user_id` = ? ORDER BY `created_at` DESC LIMIT 1", c.User.ID); err != nil {
		if store.IsNotFound(err) {
			return r, nil
		}
		return nil, err
	}
	k := store.NewAuthKey(store.Deref(newest.UserID), store.AuthKeyAPI)
	if err := h.a.Store.SaveAuthKey(k); err != nil {
		return nil, err
	}
	r.Success = true
	r.Key = k.Key
	return r, nil
}

// keys is GET /api/v2/user/keys: the user's API keys.
func (h *handlers) keys(c *httpx.Ctx) (any, error) {
	if err := permit(c, "authkeys:read"); err != nil {
		return nil, err
	}
	out := []string{}
	if err := h.a.DB.Select(&out, "SELECT `key` FROM `pastefy_auth_keys` WHERE `type` = ? AND `user_id` = ?", store.AuthKeyAPI, c.User.ID); err != nil {
		return nil, err
	}
	return out, nil
}

// deleteKey is DELETE /api/v2/user/keys/{key}: removes one of the user's keys. As in the Java server any of the
// user's keys can be removed this way, browser sessions included.
func (h *handlers) deleteKey(c *httpx.Ctx) (any, error) {
	if err := permit(c, "authkeys:delete"); err != nil {
		return nil, err
	}
	if _, err := h.a.DB.Exec("DELETE FROM `pastefy_auth_keys` WHERE `key` = ? AND `user_id` = ?", c.Param("key"), c.User.ID); err != nil {
		return nil, err
	}
	return httpx.ActionResponse{Success: true}, nil
}
