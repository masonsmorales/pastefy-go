package api

import (
	"unicode/utf8"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// adminUserJSON is a user as the Java server's admin API wrote its User model: every column except the password
// hash, timestamps as "yyyy-MM-dd HH:mm:ss" in the server's time zone, the email address under "e_mail".
type adminUserJSON struct {
	ID           string  `json:"id"`
	Name         *string `json:"name,omitempty"`
	UniqueName   *string `json:"unique_name,omitempty"`
	EMail        *string `json:"e_mail,omitempty"`
	Avatar       *string `json:"avatar,omitempty"`
	AuthID       *string `json:"auth_id,omitempty"`
	AuthProvider *string `json:"auth_provider,omitempty"`
	Type         *string `json:"type,omitempty"`
	TimeZone     *string `json:"time_zone,omitempty"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

func newAdminUser(u *store.User) *adminUserJSON {
	return &adminUserJSON{
		ID: u.ID, Name: u.Name, UniqueName: u.UniqueName, EMail: u.Email, Avatar: u.Avatar, AuthID: u.AuthID,
		AuthProvider: u.AuthProvider, Type: u.Type, TimeZone: u.TimeZone,
		CreatedAt: modelTime(u.CreatedAt), UpdatedAt: modelTime(u.UpdatedAt),
	}
}

// adminUsers is GET /api/v2/admin/users: a page of users, newest first, with search and filter[field]=value.
func (h *handlers) adminUsers(c *httpx.Ctx) (any, error) {
	if err := permit(c, "admin.users:read"); err != nil {
		return nil, err
	}
	limit, offset, err := h.a.Pagination(c)
	if err != nil {
		return nil, err
	}
	q := store.UsersTable.NewQuery()
	q.Search(c.Query("search"))
	applyQueryFilter(q, userFilters, c.QueryValues())
	if err := q.Order("createdAt", true); err != nil {
		return nil, err
	}
	clause, args := q.Clause()
	var rows []*store.User
	if err := h.a.DB.Select(&rows, "SELECT * FROM `pastefy_users`"+clause+" LIMIT ? OFFSET ?", append(args, limit, offset)...); err != nil {
		return nil, err
	}
	out := make([]*adminUserJSON, 0, len(rows))
	for _, u := range rows {
		out = append(out, newAdminUser(u))
	}
	return out, nil
}

// adminUser is GET /api/v2/admin/users/{id}.
func (h *handlers) adminUser(c *httpx.Ctx) (any, error) {
	if err := permit(c, "admin.users:read"); err != nil {
		return nil, err
	}
	u := h.a.Store.UserByID(c.Param("id"))
	if u == nil {
		return nil, httpx.NotFound()
	}
	return newAdminUser(u), nil
}

// adminDeleteUser is DELETE /api/v2/admin/users/{id}: removes the user with their pastes, folders and keys.
// The Java server answered an unknown id with a 500 (NullPointerException); here it is a 404.
func (h *handlers) adminDeleteUser(c *httpx.Ctx) (any, error) {
	if err := permit(c, "admin.users:delete"); err != nil {
		return nil, err
	}
	u := h.a.Store.UserByID(c.Param("id"))
	if u == nil {
		return nil, httpx.NotFound()
	}
	if err := h.a.Store.DeleteUser(u); err != nil {
		return nil, err
	}
	return httpx.ActionResponse{Success: true}, nil
}

// editUserRequest is the body of PUT /api/v2/admin/users/{id}; fields left out stay as they are.
type editUserRequest struct {
	Name       *string `json:"name"`        // 2 to 255 characters
	UniqueName *string `json:"unique_name"` // 2 to 33 characters
	Type       *string `json:"type"`        // USER, ADMIN, BLOCKED or AWAITING_ACCESS
}

func (r *editUserRequest) validate() error {
	if r.Name != nil {
		if n := utf8.RuneCountInString(*r.Name); n < 2 || n > 255 {
			return httpx.Validation("name must be 2 to 255 characters")
		}
	}
	if r.UniqueName != nil {
		if n := utf8.RuneCountInString(*r.UniqueName); n < 2 || n > 33 {
			return httpx.Validation("unique_name must be 2 to 33 characters")
		}
	}
	if r.Type != nil {
		switch *r.Type {
		case store.UserTypeUser, store.UserTypeAdmin, store.UserTypeBlocked, store.UserTypeAwaitingAccess:
		default:
			return httpx.Validation("type must be USER, ADMIN, BLOCKED or AWAITING_ACCESS")
		}
	}
	return nil
}

// adminEditUser is PUT /api/v2/admin/users/{id}: changes a user's display name, username or account type.
// The Java server answered an unknown id with a 500 (NullPointerException); here it is a 404.
func (h *handlers) adminEditUser(c *httpx.Ctx) (any, error) {
	if err := permit(c, "admin.users:edit"); err != nil {
		return nil, err
	}
	var req editUserRequest
	if err := c.Bind(&req); err != nil {
		return nil, err
	}
	if err := req.validate(); err != nil {
		return nil, err
	}
	u := h.a.Store.UserByID(c.Param("id"))
	if u == nil {
		return nil, httpx.NotFound()
	}
	if req.UniqueName != nil {
		u.UniqueName = req.UniqueName
	}
	if req.Name != nil {
		u.Name = req.Name
	}
	if req.Type != nil {
		u.Type = req.Type
	}
	if err := h.a.Store.SaveUser(u); err != nil {
		return nil, err
	}
	return httpx.ActionResponse{Success: true}, nil
}
