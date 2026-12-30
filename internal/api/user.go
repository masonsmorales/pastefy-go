package api

import (
	"strconv"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/pastes"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

// getUser is GET /api/v2/user: the signed-in user, or logged_in false, with the sign-in options.
func (h *handlers) getUser(c *httpx.Ctx) (any, error) {
	return resp.NewUser(h.a, c.User), nil
}

// updateSettingsRequest is the body of PUT /api/v2/user/settings.
type updateSettingsRequest struct {
	// TimeZone is an IANA name such as America/Los_Angeles, or null/"" to follow the browser.
	TimeZone *string `json:"time_zone"`
}

// updateSettings is PUT /api/v2/user/settings. For now the only setting is the time zone used to show times.
func (h *handlers) updateSettings(c *httpx.Ctx) (any, error) {
	// Settings belong to the person signed in, not to API keys or third-party access tokens
	if c.AuthKey == nil || store.Deref(c.AuthKey.Type) != store.AuthKeyUser {
		return nil, httpx.PermissionsDenied()
	}
	var req updateSettingsRequest
	if err := c.Bind(&req); err != nil {
		return nil, err
	}
	var zone *string
	if req.TimeZone != nil {
		if z := strings.TrimSpace(*req.TimeZone); z != "" {
			zone = &z
		}
	}
	if zone != nil && !validZone(*zone) {
		return nil, httpx.Errorf(400, "Unknown time zone. Use an IANA name such as America/Los_Angeles.")
	}
	u := c.User
	u.TimeZone = zone
	if err := h.a.Store.SaveUser(u); err != nil {
		return nil, err
	}
	return resp.NewUser(h.a, u), nil
}

// javaRejectedZones are names the tz database files offer that the Java server didn't accept (Java's list of zone
// ids leaves out the short ids EST, MST and HST, ROC, the zero-offset aliases GMT+0 and GMT-0, and the database's
// own helper files), so a time zone saved here is always one the Java server and browsers know.
var javaRejectedZones = map[string]bool{
	"EST": true, "MST": true, "HST": true, "ROC": true, "GMT+0": true, "GMT-0": true,
	"Factory": true, "localtime": true, "posixrules": true,
}

// validZone is timefmt.IsValidZone without the names the Java server refused.
func validZone(zone string) bool {
	return !javaRejectedZones[zone] && timefmt.IsValidZone(zone)
}

// pageParam reads the 1-based page query parameter of the older lists (10 rows a page) as a 0-based page.
// The Java server failed with a 500 on a value that isn't a number and with an SQL error on page 0 or less; here
// the first is a 400 and the second gives the first page.
func pageParam(c *httpx.Ctx) (int, error) {
	if !c.QueryHas("page") {
		return 0, nil
	}
	n, err := strconv.Atoi(c.Query("page"))
	if err != nil {
		return 0, httpx.Validation("page must be a number")
	}
	return max(n-1, 0), nil
}

// userPastesResponse is GET /api/v2/user/overview.
type userPastesResponse struct {
	Pastes []*jsonPaste  `json:"pastes"`
	Folder []*jsonFolder `json:"folder"`
}

// overview is GET /api/v2/user/overview: a page of the user's pastes outside folders, and their top-level folders.
func (h *handlers) overview(c *httpx.Ctx) (any, error) {
	if c.AuthKey != nil && (!c.AuthKey.HasPermission("pastes:read") || !c.AuthKey.HasPermission("folders:read")) {
		return nil, httpx.PermissionsDenied()
	}
	page, err := pageParam(c)
	if err != nil {
		return nil, err
	}
	a, u := h.a, c.User
	r := &userPastesResponse{Pastes: []*jsonPaste{}, Folder: []*jsonFolder{}}
	for _, p := range a.Store.Pastes("WHERE `user_id` = ? AND `folder` IS NULL ORDER BY `updated_at` DESC LIMIT 10 OFFSET ?", u.ID, page*10) {
		r.Pastes = append(r.Pastes, wrapPaste(resp.PasteFor(a, c, p, false, false)))
	}
	children := !c.QueryHas("hide_children")
	for _, f := range a.Store.Folders("WHERE `user_id` = ? AND `parent` IS NULL ORDER BY `updated_at` DESC", u.ID) {
		r.Folder = append(r.Folder, wrapFolder(resp.NewFolder(a, f, children, children, true, false)))
	}
	return r, nil
}

// userFolders is GET /api/v2/user/folders: the user's folder tree.
func (h *handlers) userFolders(c *httpx.Ctx) (any, error) {
	if err := permit(c, "folders:read"); err != nil {
		return nil, err
	}
	return wrapFolders(resp.FolderTree(h.a, c.User.ID,
		!c.QueryHas("hide_children"),
		!c.QueryHas("hide_sub_children"),
		!c.QueryHas("hide_pastes"),
	)), nil
}

// userPastes is GET /api/v2/user/pastes: the user's pastes, with the paste list parameters.
func (h *handlers) userPastes(c *httpx.Ctx) (any, error) {
	if err := permit(c, "pastes:read"); err != nil {
		return nil, err
	}
	p, err := pastes.ParseListParams(h.a, c)
	if err != nil {
		return nil, err
	}
	p.SetFilter("userId", c.User.ID)
	list, err := pastes.List(h.a, c, p, false)
	if err != nil {
		return nil, err
	}
	return wrapPastes(list), nil
}

// sharedPastes is GET /api/v2/user/sharedpastes, deprecated in the Java server (sharing isn't offered anymore):
// a page of the pastes shared with the user. A share whose paste is gone is removed and shown as a missing paste.
func (h *handlers) sharedPastes(c *httpx.Ctx) (any, error) {
	if err := permit(c, "sharedpastes:read"); err != nil {
		return nil, err
	}
	page, err := pageParam(c)
	if err != nil {
		return nil, err
	}
	a := h.a
	var shares []*store.SharedPaste
	if err := a.DB.Select(&shares, "SELECT * FROM `pastefy_shared_pastes` WHERE `target_id` = ? ORDER BY `updated_at` DESC LIMIT 10 OFFSET ?", c.User.ID, page*10); err != nil {
		return nil, err
	}
	out := []*jsonPaste{}
	for _, s := range shares {
		p := a.Store.PasteByKey(store.Deref(s.Paste))
		if p == nil {
			if _, err := a.DB.Exec("DELETE FROM `pastefy_shared_pastes` WHERE `id` = ?", s.ID); err != nil {
				return nil, err
			}
			out = append(out, wrapPaste(resp.NewPaste(a, nil, c.User, false, false)))
			continue
		}
		out = append(out, wrapPaste(resp.PasteFor(a, c, p, false, false)))
	}
	return out, nil
}

// starredPastes is GET /api/v2/user/starred-pastes: the pastes the user starred that they may still see.
func (h *handlers) starredPastes(c *httpx.Ctx) (any, error) {
	if err := permit(c, "stars:read"); err != nil {
		return nil, err
	}
	p, err := pastes.ParseListParams(h.a, c)
	if err != nil {
		return nil, err
	}
	p.SetFilter("starredBy", c.User.ID)
	list, err := pastes.List(h.a, c, p, true)
	if err != nil {
		return nil, err
	}
	return wrapPastes(list), nil
}
