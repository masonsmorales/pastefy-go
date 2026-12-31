package pastes

import (
	"encoding/json"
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

// bodyOverhead is room for the JSON (or multipart framing) around a paste's text.
const bodyOverhead = 1 << 20

// checkPasteSize refuses a paste's text over PASTEFY_PASTE_MAX_SIZE (counted in UTF-8 bytes) with 413.
func checkPasteSize(a *app.App, content string) error {
	if a.PasteMaxSize <= 0 || int64(len(content)) <= a.PasteMaxSize {
		return nil
	}
	return httpx.Errorf(413, "The paste is larger than this server's limit of %s.", config.HumanSize(a.PasteMaxSize))
}

// maxRequestBody is the largest body of any kind the server accepts (the larger of the text paste and upload
// limits, plus room for the framing), or -1 when the text paste limit is off.
func maxRequestBody(a *app.App) int64 {
	if a.PasteMaxSize <= 0 {
		return -1
	}
	text := a.PasteMaxSize + bodyOverhead
	var upload int64
	if a.Files != nil && a.Files.Enabled() {
		upload = a.Files.MaxSize() + bodyOverhead
	}
	return max(text, upload)
}

// checkRequestBody refuses a request body that is larger than any paste could be before it is read: 413 when
// Content-Length is over the limit, 411 when a chunked body has no Content-Length. A JSON body may be at most
// PASTEFY_PASTE_MAX_SIZE plus 1 MB; a multipart one at most the larger of that and the upload limit plus 1 MB.
// With PASTEFY_PASTE_MAX_SIZE=0 nothing is checked. It reports whether it wrote the refusal. The Java server does
// this in a before-interceptor for every route; here the paste handlers call it before reading their bodies.
func checkRequestBody(a *app.App, c *httpx.Ctx) bool {
	if a.PasteMaxSize <= 0 {
		return false
	}
	limit := a.PasteMaxSize + bodyOverhead
	if strings.HasPrefix(strings.ToLower(c.Header("Content-Type")), "multipart/") {
		limit = maxRequestBody(a)
	}
	r := c.R
	if r.ContentLength < 0 {
		for _, te := range r.TransferEncoding {
			if strings.Contains(strings.ToLower(te), "chunked") {
				rejectBody(c, 411, "Send a Content-Length header with this request.")
				return true
			}
		}
		return false
	}
	if r.ContentLength > limit {
		rejectBody(c, 413, "The request is larger than this server accepts ("+config.HumanSize(limit-bodyOverhead)+").")
		return true
	}
	return false
}

// rejectBody writes the Java server's short refusal of a request body and closes the connection, since the body
// is left unread.
func rejectBody(c *httpx.Ctx, status int, message string) {
	b, _ := json.Marshal(struct {
		Success bool   `json:"success"`
		Error   bool   `json:"error"`
		Message string `json:"message"`
	}{false, true, message})
	c.SetHeader("Content-Type", "application/json")
	c.SetHeader("Connection", "close")
	c.W.WriteHeader(status)
	c.W.Write(b)
	c.MarkWritten()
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
