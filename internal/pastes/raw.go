package pastes

import (
	"fmt"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// raw is GET /{id}/raw: the paste's text (or one part of a multi-paste with ?part=name), or the uploaded file as a
// download.
func raw(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		p := a.Store.PasteByKey(c.Param("id"))
		c.SetHeader("Content-Type", "text/plain; charset=utf-8")
		if p == nil {
			c.Status(404)
			return "404 - Paste not found", nil
		}
		if p.IsPrivate() && !p.OwnedBy(c.User) {
			return nil, httpx.PastePrivate()
		}
		if p.IsPublic() {
			addInterest(a, p, 1)
		}
		if a.Analytics != nil {
			a.Analytics.Track(c, p, c.User, app.VisitRaw)
		}
		if p.IsFile() {
			// Uploaded files are always sent as a download from the raw URL
			return sendFile(a, c, p, false)
		}
		if c.QueryHas("part") && p.GetType() == store.PasteTypeMultiPaste {
			name := c.Query("part")
			var found map[string]any
			for _, part := range a.Store.MultiPasteParts(p) {
				if n, ok := part["name"].(string); ok && n == name {
					found = part
					break
				}
			}
			if found == nil {
				// The Java server failed here with NoSuchElementException
				return nil, &httpx.Error{Status: 500, Name: "NoSuchElementException"}
			}
			if contents, ok := found["contents"]; ok && contents != nil {
				if s, ok := contents.(string); ok {
					return s, nil
				}
				return fmt.Sprint(contents), nil
			}
		}
		return a.Store.Content(p, true), nil
	}
}
