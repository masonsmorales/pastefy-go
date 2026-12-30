package api

import (
	"time"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// modelTime formats a timestamp of a database row the Java server returned as is: "yyyy-MM-dd HH:mm:ss" in the
// server's time zone (its JSON mapper's default date format).
func modelTime(t time.Time) string { return t.In(time.Local).Format("2006-01-02 15:04:05") }

// notificationJSON is a notification as the Java server wrote its Notification model.
type notificationJSON struct {
	ID          int     `json:"id"`
	Message     *string `json:"message,omitempty"`
	UserID      *string `json:"user_id,omitempty"`
	URL         *string `json:"url,omitempty"`
	AlreadyRead bool    `json:"already_read"`
	Received    bool    `json:"received"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
}

// addNotification is POST /api/v2/user/notification. The Java server never finished it: it checks the permission
// and answers {"success": false}.
func (h *handlers) addNotification(c *httpx.Ctx) (any, error) {
	if err := permit(c, "notifications:create"); err != nil {
		return nil, err
	}
	return httpx.ActionResponse{}, nil
}

// notifications is GET /api/v2/user/notification: the user's notifications (not_received or not_read narrow the
// list). The returned notifications are then marked received; the response still shows them as they were.
func (h *handlers) notifications(c *httpx.Ctx) (any, error) {
	if err := permit(c, "notifications:read"); err != nil {
		return nil, err
	}
	where := "WHERE `user_id` = ?"
	args := []any{c.User.ID}
	if c.QueryHas("not_received") {
		where += " AND `received` = ?"
		args = append(args, false)
	}
	if c.QueryHas("not_read") {
		where += " AND `already_read` = ?"
		args = append(args, false)
	}
	var rows []*store.Notification
	if err := h.a.DB.Select(&rows, "SELECT * FROM `pastefy_notification` "+where, args...); err != nil {
		return nil, err
	}
	out := make([]*notificationJSON, 0, len(rows))
	for _, n := range rows {
		out = append(out, &notificationJSON{
			ID: n.ID, Message: n.Message, UserID: n.UserID, URL: n.URL,
			AlreadyRead: store.Deref(n.AlreadyRead), Received: store.Deref(n.Received),
			CreatedAt: modelTime(n.CreatedAt), UpdatedAt: modelTime(n.UpdatedAt),
		})
	}
	if len(rows) > 0 {
		// Like every update through the Java ORM, this one also sets updated_at
		if _, err := h.a.DB.Exec("UPDATE `pastefy_notification` SET `received` = ?, `updated_at` = ? "+where, append([]any{true, store.Now()}, args...)...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// readAllNotifications is GET /api/v2/user/notification/readall: marks every unread notification read.
func (h *handlers) readAllNotifications(c *httpx.Ctx) (any, error) {
	if err := permit(c, "notifications:edit"); err != nil {
		return nil, err
	}
	if _, err := h.a.DB.Exec("UPDATE `pastefy_notification` SET `received` = ?, `already_read` = ?, `updated_at` = ? WHERE `user_id` = ? AND `already_read` = ?",
		true, true, store.Now(), c.User.ID, false); err != nil {
		return nil, err
	}
	return httpx.ActionResponse{Success: true}, nil
}
