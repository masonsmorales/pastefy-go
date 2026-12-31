package pastes

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

// CreatePasteResponse is the answer to creating a paste or uploading a file.
type CreatePasteResponse struct {
	Success bool        `json:"success"`
	Paste   *resp.Paste `json:"paste,omitempty"`
}

// TagsResponse is the answer to PUT /api/v2/paste/{id}/tags.
type TagsResponse struct {
	Success bool     `json:"success"`
	Tags    []string `json:"tags"`
}

// validationFailed is a request body that fails a required-field rule. The Java server sent no message for these.
func validationFailed() error {
	return &httpx.Error{Status: 400, Name: "ValidationException", Public: true}
}

// runtimeError is the Java server's bare RuntimeException: a 500 with no message.
func runtimeError() error {
	return &httpx.Error{Status: 500, Name: "RuntimeException"}
}

// cutJava cuts s to n UTF-16 code units, as Java's substring(0, n) on a longer string does. A surrogate pair is
// never split.
func cutJava(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	if n > 0 && utf16.IsSurrogate(rune(u[n-1])) && u[n-1] < 0xDC00 {
		n--
	}
	return string(utf16.Decode(u[:n]))
}

// maxTimestamp is the last moment a MySQL or MariaDB TIMESTAMP column can hold.
var maxTimestamp = time.Date(2038, 1, 19, 3, 14, 7, 0, time.UTC)

// setExpireAt sets the expiry from an ISO-8601 time with an offset or the older zoneless "yyyy-MM-dd HH:mm[:ss]"
// (read in the server's zone); anything else is refused with 400. On MySQL and MariaDB, whose TIMESTAMP columns end
// in January 2038, a later expiry is refused with 400 too (it would fail or be stored as already expired).
func setExpireAt(a *app.App, p *store.Paste, value string) error {
	t, ok := timefmt.Parse(value)
	if !ok {
		return httpx.Errorf(400, "Invalid expiry time. Use ISO-8601, for example 2026-12-30T02:00:00Z")
	}
	if t.After(maxTimestamp) && a.DB != nil && a.DB.Driver == "mysql" {
		return httpx.Errorf(400, "The expiry can't be later than January 18, 2038 on this server's database")
	}
	p.ExpireAt = &t
	return nil
}

// javaBlank is Java's String.isBlank: empty or only whitespace.
func javaBlank(s string) bool {
	return strings.TrimFunc(s, isJavaWhitespace) == ""
}

// pasteReader is the user a paste read counts as: a key without pastes:read reads like a signed-out visitor, so it
// can't open its owner's private pastes (the Java server's AuthKey.pasteReader).
func pasteReader(c *httpx.Ctx) *store.User {
	if c.AuthKey != nil && !c.AuthKey.HasPermission("pastes:read") {
		return nil
	}
	return c.User
}

// checkPasteSize refuses a paste's text over PASTEFY_PASTE_MAX_SIZE (counted in UTF-8 bytes) with 413.
func checkPasteSize(a *app.App, content string) error {
	if a.PasteMaxSize <= 0 || int64(len(content)) <= a.PasteMaxSize {
		return nil
	}
	return httpx.Errorf(413, "The paste is larger than this server's limit of %s.", config.HumanSize(a.PasteMaxSize))
}

// addInterest raises a public paste's engagement score in the background.
func addInterest(a *app.App, p *store.Paste, score int) {
	cp := *p
	a.Store.Async(func() { a.Store.AddInterest(&cp, score) })
}

// accessiblePaste returns the paste, 404 when there is none and 403 when it is private and not the user's.
func accessiblePaste(a *app.App, key string, u *store.User) (*store.Paste, error) {
	p := a.Store.PasteByKey(key)
	if p == nil {
		return nil, httpx.NotFound()
	}
	if p.IsPrivate() && !p.OwnedBy(u) {
		return nil, httpx.PastePrivate()
	}
	return p, nil
}

// checkPermission fails with 403 unless the request's key has one of the permissions (requests without a key pass,
// as in the Java server).
func checkPermission(c *httpx.Ctx, permissions ...string) error {
	if c.AuthKey != nil && !c.AuthKey.HasAnyPermission(permissions...) {
		return httpx.PermissionsDenied()
	}
	return nil
}

// isJavaWhitespace is Java's Character.isWhitespace: Unicode space, line and paragraph separators except the
// non-breaking ones, and the ASCII controls \t, \n, \v, \f, \r and U+001C to U+001F.
func isJavaWhitespace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r >= 0x1C && r <= 0x1F:
		return true
	case r == 0xA0 || r == 0x2007 || r == 0x202F:
		return false
	}
	return unicode.In(r, unicode.Zs, unicode.Zl, unicode.Zp)
}
