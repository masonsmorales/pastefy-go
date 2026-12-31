package pastes

import (
	"strconv"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

const (
	commentsDefaultPageLimit = 10
	commentsMaxPageLimit     = 30
	commentMaxLength         = 2000
	commentMaxLineRange      = 1000
)

// CommentResponse is a paste comment in API responses.
type CommentResponse struct {
	ID        int                `json:"id"`
	Content   *string            `json:"content,omitempty"`
	ParentID  *int               `json:"parent_id,omitempty"`
	LineFrom  *int               `json:"line_from,omitempty"`
	LineTo    *int               `json:"line_to,omitempty"`
	CreatedAt *string            `json:"created_at,omitempty"`
	User      *resp.PublicUser   `json:"user,omitempty"`
	Replies   []*CommentResponse `json:"replies"`
}

// CommentMarkerResponse lists who commented on a line (two profiles at most, the rest counted).
type CommentMarkerResponse struct {
	Line               int                `json:"line"`
	Profiles           []*resp.PublicUser `json:"profiles"`
	AdditionalProfiles int                `json:"additional_profiles"`
}

// createCommentRequest is the body of POST /api/v2/paste/{id}/comments.
type createCommentRequest struct {
	Content  *string `json:"content"`
	ParentID *int    `json:"parent_id"`
	LineFrom *int    `json:"line_from"`
	LineTo   *int    `json:"line_to"`
}

// Validate checks a new comment.
func (r *createCommentRequest) Validate() error {
	if r.Content == nil || javaTrim(*r.Content) == "" {
		return httpx.Errorf(400, "Comment content is required")
	}
	if javaLen(javaTrim(*r.Content)) > commentMaxLength {
		return httpx.Errorf(400, "Comment content must not exceed 2000 characters")
	}
	if r.LineFrom == nil && r.LineTo != nil {
		return httpx.Errorf(400, "line_to requires line_from")
	}
	if r.LineFrom != nil && *r.LineFrom < 1 {
		return httpx.Errorf(400, "line_from must be positive")
	}
	if r.LineTo != nil && *r.LineTo < *r.LineFrom {
		return httpx.Errorf(400, "line_to must not be smaller than line_from")
	}
	if r.LineTo != nil && *r.LineTo-*r.LineFrom >= commentMaxLineRange {
		return httpx.Errorf(400, "Comment line ranges must not exceed 1000 lines")
	}
	return nil
}

func newCommentResponse(a *app.App, cm *store.PasteComment, fetchReplies bool) *CommentResponse {
	created := timefmt.ISO(cm.CreatedAt)
	r := &CommentResponse{
		ID: cm.ID, Content: cm.Content, ParentID: cm.ParentID, LineFrom: cm.LineFrom, LineTo: cm.LineTo,
		CreatedAt: &created, Replies: []*CommentResponse{},
	}
	if u := a.Store.UserByID(store.Deref(cm.UserID)); u != nil {
		r.User = resp.NewPublicUser(u)
	}
	if fetchReplies {
		var replies []*store.PasteComment
		a.DB.Select(&replies, "SELECT * FROM `pastefy_paste_comments` WHERE `parent_id` = ? ORDER BY `created_at`, `id`", cm.ID)
		for _, reply := range replies {
			r.Replies = append(r.Replies, newCommentResponse(a, reply, false))
		}
	}
	return r
}

// positiveQuery reads a whole-number query parameter, at least 1; a missing or unreadable value gives fallback.
func positiveQuery(c *httpx.Ctx, name string, fallback int) int {
	v := strconv.Itoa(fallback)
	if c.QueryHas(name) {
		v = c.Query(name)
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return fallback
	}
	return max(1, int(n))
}

// comments is GET /api/v2/paste/{pasteId}/comments: top-level comments, newest first, with their replies.
func comments(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		pasteID := c.Param("pasteId")
		if _, err := accessiblePaste(a, pasteID, c.User); err != nil {
			return nil, err
		}
		page := positiveQuery(c, "page", 1)
		limit := min(positiveQuery(c, "page_limit", commentsDefaultPageLimit), commentsMaxPageLimit)
		where := "WHERE `paste` = ? AND `parent_id` IS NULL"
		args := []any{pasteID}
		if c.QueryHas("line") {
			where += " AND `line_from` = ?"
			args = append(args, positiveQuery(c, "line", 1))
		}
		args = append(args, limit, (page-1)*limit)
		var rows []*store.PasteComment
		if err := a.DB.Select(&rows, "SELECT * FROM `pastefy_paste_comments` "+where+" ORDER BY `created_at` DESC, `id` LIMIT ? OFFSET ?", args...); err != nil {
			return nil, err
		}
		out := make([]*CommentResponse, 0, len(rows))
		for _, row := range rows {
			out = append(out, newCommentResponse(a, row, true))
		}
		return out, nil
	}
}

// commentMarkers is GET /api/v2/paste/{pasteId}/comments/markers: for each commented line, who commented.
func commentMarkers(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		pasteID := c.Param("pasteId")
		if _, err := accessiblePaste(a, pasteID, c.User); err != nil {
			return nil, err
		}
		var rows []*store.PasteComment
		if err := a.DB.Select(&rows, "SELECT * FROM `pastefy_paste_comments` WHERE `paste` = ? AND `line_from` IS NOT NULL ORDER BY `created_at`, `id`", pasteID); err != nil {
			return nil, err
		}
		var lines []int
		profiles := map[int][]*resp.PublicUser{}
		seen := map[int]map[string]bool{}
		users := map[string]*store.User{}
		for _, row := range rows {
			uid := store.Deref(row.UserID)
			u, ok := users[uid]
			if !ok {
				u = a.Store.UserByID(uid)
				users[uid] = u
			}
			if u == nil {
				continue
			}
			line := *row.LineFrom
			if seen[line] == nil {
				seen[line] = map[string]bool{}
				lines = append(lines, line)
			}
			if !seen[line][u.ID] {
				seen[line][u.ID] = true
				profiles[line] = append(profiles[line], resp.NewPublicUser(u))
			}
		}
		out := make([]*CommentMarkerResponse, 0, len(lines))
		for _, line := range lines {
			all := profiles[line]
			shown := all[:min(2, len(all))]
			out = append(out, &CommentMarkerResponse{Line: line, Profiles: shown, AdditionalProfiles: len(all) - len(shown)})
		}
		return out, nil
	}
}

// createComment is POST /api/v2/paste/{pasteId}/comments.
func createComment(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var req createCommentRequest
		if checkRequestBody(a, c) {
			return nil, nil
		}
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if err := checkPermission(c, "comments:create"); err != nil {
			return nil, err
		}
		pasteID := c.Param("pasteId")
		if _, err := accessiblePaste(a, pasteID, c.User); err != nil {
			return nil, err
		}
		if err := req.Validate(); err != nil {
			return nil, err
		}
		now := store.Now()
		cm := &store.PasteComment{
			Paste: store.Ptr(pasteID), UserID: store.Ptr(c.User.ID), Content: store.Ptr(javaTrim(*req.Content)),
			LineFrom: req.LineFrom, LineTo: req.LineTo, CreatedAt: now, UpdatedAt: now,
		}
		if req.ParentID != nil {
			parent := commentByID(a, *req.ParentID)
			if parent == nil || store.Deref(parent.Paste) != pasteID {
				return nil, httpx.NotFound()
			}
			if parent.ParentID == nil {
				cm.ParentID = store.Ptr(parent.ID)
			} else {
				cm.ParentID = parent.ParentID
			}
		}
		if err := a.DB.Insert("paste_comments", cm); err != nil {
			return nil, err
		}
		return newCommentResponse(a, cm, false), nil
	}
}

func commentByID(a *app.App, id int) *store.PasteComment {
	var cm store.PasteComment
	if err := a.DB.Get(&cm, "SELECT * FROM `pastefy_paste_comments` WHERE `id` = ? LIMIT 1", id); err != nil {
		return nil
	}
	return &cm
}

// deleteComment is DELETE /api/v2/paste/{pasteId}/comments/{commentId}: the author, the paste's owner or an admin
// may delete a comment; its replies go with it.
func deleteComment(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "comments:delete"); err != nil {
			return nil, err
		}
		pasteID := c.Param("pasteId")
		p := a.Store.PasteByKey(pasteID)
		id, err := strconv.ParseInt(c.Param("commentId"), 10, 32)
		if err != nil {
			return nil, httpx.NotFound()
		}
		cm := commentByID(a, int(id))
		if p == nil || cm == nil || store.Deref(cm.Paste) != pasteID {
			return nil, httpx.NotFound()
		}
		if !c.User.IsAdmin() && c.User.ID != store.Deref(cm.UserID) && !p.OwnedBy(c.User) {
			return nil, httpx.PermissionsDenied()
		}
		a.DB.Exec("DELETE FROM `pastefy_paste_comments` WHERE `parent_id` = ?", cm.ID)
		if _, err := a.DB.Exec("DELETE FROM `pastefy_paste_comments` WHERE `id` = ?", cm.ID); err != nil {
			return nil, err
		}
		return httpx.ActionResponse{Success: true}, nil
	}
}
