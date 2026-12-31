package pastes

import (
	"log"
	"regexp"
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/resp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// createRequest is the body of POST /api/v2/paste. Fields start with the Java defaults; a JSON null clears them.
type createRequest struct {
	Title      *string   `json:"title"`
	Content    *string   `json:"content"`
	Encrypted  *bool     `json:"encrypted"`
	Folder     *string   `json:"folder"`
	ExpireAt   *string   `json:"expire_at"`
	ForkedFrom *string   `json:"forked_from"`
	Tags       []*string `json:"tags"`
	Visibility *string   `json:"visibility"`
	Type       *string   `json:"type"`
	AI         *bool     `json:"ai"`
}

// editRequest is the body of PUT /api/v2/paste/{id}; only the fields that are set change.
type editRequest struct {
	Title      *string   `json:"title"`
	Content    *string   `json:"content"`
	Encrypted  *bool     `json:"encrypted"`
	Folder     *string   `json:"folder"`
	Type       *string   `json:"type"`
	Tags       []*string `json:"tags"`
	Visibility *string   `json:"visibility"`
	ExpireAt   *string   `json:"expire_at"`
}

// setTagsRequest is the body of PUT /api/v2/paste/{id}/tags: the complete new tag list.
type setTagsRequest struct {
	Tags []*string `json:"tags"`
}

func validVisibility(v *string) bool {
	if v == nil {
		return true
	}
	switch *v {
	case store.VisibilityPublic, store.VisibilityUnlisted, store.VisibilityPrivate:
		return true
	}
	return false
}

func validType(t *string) bool {
	if t == nil {
		return true
	}
	switch *t {
	case store.PasteTypePaste, store.PasteTypeMultiPaste, store.PasteTypeFile:
		return true
	}
	return false
}

func (r *createRequest) validate() error {
	// Java's mapper refused unknown enum names and the @Required content
	if r.Content == nil || !validVisibility(r.Visibility) || !validType(r.Type) {
		return validationFailed()
	}
	return nil
}

// create is POST /api/v2/paste.
func create(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		req := createRequest{
			Title: store.Ptr(""), Encrypted: store.Ptr(false), Visibility: store.Ptr(store.VisibilityPublic),
			Type: store.Ptr(store.PasteTypePaste), AI: store.Ptr(false),
		}
		if checkRequestBody(a, c) {
			return nil, nil
		}
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if err := req.validate(); err != nil {
			return nil, err
		}
		if err := checkPermission(c, "pastes:create", "pastes:write"); err != nil {
			return nil, err
		}
		if store.Deref(req.Type) == store.PasteTypeFile {
			return nil, httpx.Errorf(400, "Upload files with POST /api/v2/paste/file")
		}

		p := store.NewPaste()
		if c.User != nil {
			p.UserID = store.Ptr(c.User.ID)
			if req.Folder != nil {
				if f := a.Store.FolderByKey(*req.Folder); f != nil && store.Deref(f.UserID) == c.User.ID {
					p.Folder = f.Key
				}
			}
		}
		if err := checkPasteSize(a, *req.Content); err != nil {
			return nil, err
		}
		p.Title = req.Title
		p.SetContent(*req.Content)
		encrypted := store.Deref(req.Encrypted)
		p.Encrypted = store.Ptr(encrypted)
		p.Type = req.Type
		// Only the owner can open a private paste, so a paste with no owner can't be private
		if c.User == nil && store.Deref(req.Visibility) == store.VisibilityPrivate {
			return nil, httpx.Errorf(400, "Sign in to make a private paste, or choose Unlisted to share it by link")
		}
		p.Visibility = req.Visibility

		if req.ForkedFrom != nil {
			if from := a.Store.PasteByKey(*req.ForkedFrom); from != nil {
				p.ForkedFrom = req.ForkedFrom
				if from.IsPublic() {
					addInterest(a, from, 10)
				}
			}
		}
		// Shorter values were ignored by the Java server rather than refused
		if req.ExpireAt != nil && javaLen(*req.ExpireAt) >= 16 {
			if err := setExpireAt(a, p, *req.ExpireAt); err != nil {
				return nil, err
			}
		}
		if err := a.Store.SavePaste(p); err != nil {
			return nil, err
		}
		var requested []string
		for _, t := range req.Tags {
			if t == nil {
				continue
			}
			requested = append(requested, *t)
			a.Store.AddTag(p, *t)
		}

		out := CreatePasteResponse{Success: true, Paste: resp.PasteFor(a, c, p, true, true)}

		if store.Deref(req.AI) && !encrypted && a.AI != nil {
			go generateAITags(a, p, req.Tags != nil, requested)
		}
		return out, nil
	}
}

// generateAITags adds up to five AI-suggested tags that weren't asked for and, for text pastes, fills in a missing
// title or file extension from the suggestion.
func generateAITags(a *app.App, p *store.Paste, hadTags bool, requested []string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("AI tags for paste %s failed: %v", p.Key, r)
		}
	}()
	res, err := a.AI.GenerateTags(p)
	if err != nil {
		return
	}
	count := 0
	for _, t := range res.Tags {
		if hadTags && contains(requested, t) {
			continue
		}
		count++
		if count < 6 {
			a.Store.AddTag(p, t)
		}
	}
	if p.GetType() != store.PasteTypePaste || p.Type == nil || p.Title == nil {
		return
	}
	if *p.Title == "" && res.FileName != "" {
		p.Title = store.Ptr(res.FileName)
		if err := a.Store.SavePaste(p); err != nil {
			return
		}
	}
	if !strings.Contains(*p.Title, ".") && res.FileExtension != "" {
		p.Title = store.Ptr(*p.Title + "." + res.FileExtension)
		a.Store.SavePaste(p)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// list is GET /api/v2/paste.
func list(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "pastes:read"); err != nil {
			return nil, err
		}
		params, err := ParseListParams(a, c)
		if err != nil {
			return nil, err
		}
		return List(a, c, params, true)
	}
}

// edit is PUT /api/v2/paste/{id}.
func edit(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var req editRequest
		if checkRequestBody(a, c) {
			return nil, nil
		}
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if !validVisibility(req.Visibility) || !validType(req.Type) {
			return nil, validationFailed()
		}
		if err := checkPermission(c, "pastes:edit", "pastes:write"); err != nil {
			return nil, err
		}
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil {
			return nil, httpx.NotFound()
		}
		if !p.OwnedBy(c.User) && !c.User.IsAdmin() {
			return nil, httpx.PermissionsDenied()
		}
		// A file paste keeps its file; only its details (title, tags, visibility, expiry, folder) can change
		if p.IsFile() && (req.Content != nil || (req.Type != nil && *req.Type != store.PasteTypeFile) || store.Deref(req.Encrypted)) {
			return nil, httpx.Errorf(400, "A file paste's file can't be edited. Upload a new file instead.")
		}
		if !p.IsFile() && store.Deref(req.Type) == store.PasteTypeFile {
			return nil, httpx.Errorf(400, "A text paste can't be turned into a file paste")
		}
		if req.Title != nil {
			p.Title = req.Title
		}
		if req.Content != nil {
			if err := checkPasteSize(a, *req.Content); err != nil {
				return nil, err
			}
			p.SetContent(*req.Content)
		}
		if req.Folder != nil && *req.Folder != store.Deref(p.Folder) {
			if *req.Folder == "" {
				// "" takes the paste out of its folder
				p.Folder = nil
			} else {
				target := a.Store.FolderByKey(*req.Folder)
				if target == nil {
					return nil, httpx.Errorf(400, "That folder doesn't exist")
				}
				// Admins can file any paste in any folder; everyone else only in their own folders. The paste keeps
				// its owner.
				if !c.User.IsAdmin() && store.Deref(target.UserID) != c.User.ID {
					return nil, httpx.Errorf(403, "You can only put a paste in one of your own folders")
				}
				p.Folder = target.Key
			}
		}
		if req.Type != nil {
			p.Type = req.Type
		}
		if req.Encrypted != nil {
			p.Encrypted = req.Encrypted
		}
		if req.Visibility != nil {
			// Only the owner can open a private paste, so a paste with no owner can't become private
			if *req.Visibility == store.VisibilityPrivate && p.UserID == nil {
				return nil, httpx.Errorf(400, "A paste with no owner can't be private, because nobody could open it")
			}
			p.Visibility = req.Visibility
		}
		if req.ExpireAt != nil && javaBlank(*req.ExpireAt) {
			// "" removes the expiry; leaving the field out keeps it
			p.ExpireAt = nil
		} else if req.ExpireAt != nil && javaLen(*req.ExpireAt) >= 16 {
			if err := setExpireAt(a, p, *req.ExpireAt); err != nil {
				return nil, err
			}
		}
		if req.Tags != nil {
			current := a.Store.Tags(p)
			var wanted []string
			for _, t := range req.Tags {
				if t != nil {
					wanted = append(wanted, *t)
				}
			}
			for _, t := range wanted {
				if !contains(current, t) {
					a.Store.AddTag(p, t)
				}
			}
			for _, t := range current {
				if !contains(wanted, t) {
					a.DB.Exec("DELETE FROM `pastefy_paste_tags` WHERE `paste` = ? AND `tag` = ?", p.Key, t)
					// Keep the tag's paste count right now that this paste no longer has it
					a.Store.UpdateTagCount(t)
				}
			}
		}
		if err := a.Store.SavePaste(p); err != nil {
			return nil, err
		}
		return httpx.ActionResponse{Success: true}, nil
	}
}

// get is GET /api/v2/paste/{id}. A key without pastes:read reads like a signed-out visitor.
func get(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		user := pasteReader(c)
		p, err := accessiblePaste(a, c.Param("id"), user)
		if err != nil {
			return nil, err
		}
		fromFrontend := strings.EqualFold(c.Query("from_frontend"), "true")
		if p.IsPublic() && !p.OwnedBy(user) {
			score := 2
			if fromFrontend {
				score = 4
				if user == nil {
					score = 5
				}
			}
			addInterest(a, p, score)
		}
		if a.Analytics != nil && fromFrontend {
			a.Analytics.Track(c, p, user, app.VisitPage)
		}
		return resp.PasteForViewer(a, c, p, user, true, true), nil
	}
}

// remove is DELETE /api/v2/paste/{id}.
func remove(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "pastes:delete"); err != nil {
			return nil, err
		}
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil {
			return nil, httpx.NotFound()
		}
		if !p.OwnedBy(c.User) && !c.User.IsAdmin() {
			return nil, httpx.PermissionsDenied()
		}
		if err := a.Store.DeletePaste(p); err != nil {
			return nil, err
		}
		return httpx.ActionResponse{Success: true}, nil
	}
}

// controlChars are Java's \p{Cntrl}: the ASCII control characters.
var controlChars = regexp.MustCompile(`[\x00-\x1F\x7F]`)

// CleanTags turns a requested tag list into the tags to keep: control characters removed, trimmed, empty ones
// dropped, cut to 30 characters, duplicates removed, at most 20.
func CleanTags(raw []*string) []string {
	wanted := []string{}
	seen := map[string]bool{}
	for _, r := range raw {
		if r == nil {
			continue
		}
		tag := javaTrim(controlChars.ReplaceAllString(*r, ""))
		if tag == "" {
			continue
		}
		if javaLen(tag) > maxTagLength {
			tag = javaTrim(cutJava(tag, maxTagLength))
		}
		if !seen[tag] {
			seen[tag] = true
			wanted = append(wanted, tag)
		}
		if len(wanted) >= 20 {
			break
		}
	}
	return wanted
}

// setTags is PUT /api/v2/paste/{id}/tags. Any signed-in user may replace the tags of a public paste (signed-out
// visitors too when PASTEFY_ANONYMOUS_TAG_EDITING is on); on other pastes only the owner or an admin may.
func setTags(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var req setTagsRequest
		if checkRequestBody(a, c) {
			return nil, nil
		}
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if req.Tags == nil {
			return nil, validationFailed()
		}
		if c.User == nil && !a.AnonymousTagEditing {
			return nil, httpx.Authentication()
		}
		if err := checkPermission(c, "pastes:edit", "pastes:write"); err != nil {
			return nil, err
		}
		p := a.Store.PasteByKey(c.Param("id"))
		if p == nil {
			return nil, httpx.NotFound()
		}
		owner := p.OwnedBy(c.User)
		admin := c.User.IsAdmin()
		if !p.IsPublic() && !owner && !admin {
			if p.IsPrivate() {
				return nil, httpx.NotFound()
			}
			return nil, httpx.PermissionsDenied()
		}

		wanted := CleanTags(req.Tags)
		current := a.Store.Tags(p)
		for _, tag := range wanted {
			if !contains(current, tag) {
				a.DB.Insert("paste_tags", &store.PasteTag{Paste: store.Ptr(p.Key), Tag: store.Ptr(tag)})
				a.Store.UpdateTagCount(tag)
			}
		}
		for _, tag := range current {
			if !contains(wanted, tag) {
				a.DB.Exec("DELETE FROM `pastefy_paste_tags` WHERE `paste` = ? AND `tag` = ?", p.Key, tag)
				a.Store.UpdateTagCount(tag)
			}
		}
		if a.Store.Search != nil {
			cp := *p
			a.Store.Async(func() { a.Store.Search.UpdateTags(&cp) })
		}
		return TagsResponse{Success: true, Tags: a.Store.Tags(p)}, nil
	}
}

// star is POST /api/v2/paste/{id}/star.
func star(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "stars:create"); err != nil {
			return nil, err
		}
		p, err := accessiblePaste(a, c.Param("id"), c.User)
		if err != nil {
			return nil, err
		}
		a.Store.Star(c.User, p)
		return httpx.ActionResponse{Success: true}, nil
	}
}

// unstar is DELETE /api/v2/paste/{id}/star.
func unstar(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "stars:delete"); err != nil {
			return nil, err
		}
		p, err := accessiblePaste(a, c.Param("id"), c.User)
		if err != nil {
			return nil, err
		}
		a.Store.Unstar(c.User, p)
		return httpx.ActionResponse{Success: true}, nil
	}
}

// addFriend is the deprecated POST /api/v2/paste/{id}/friend, which the Java server never implemented.
func addFriend(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		var req struct {
			Friend *string `json:"friend"`
		}
		if err := c.Bind(&req); err != nil {
			return nil, err
		}
		if req.Friend == nil {
			return nil, validationFailed()
		}
		return nil, runtimeError()
	}
}

// aiAnalysis is POST /api/v2/paste/{id}/ai-analysis (admins): it queues the paste for an AI summary.
func aiAnalysis(a *app.App) httpx.Handler {
	return func(c *httpx.Ctx) (any, error) {
		if err := checkPermission(c, "pastes.ai_analysis:create"); err != nil {
			return nil, err
		}
		if a.AI == nil {
			// The Java server answered "AI features are disabled" as a bare RuntimeException
			return nil, runtimeError()
		}
		p, err := accessiblePaste(a, c.Param("id"), c.User)
		if err != nil {
			return nil, err
		}
		a.AI.EnqueueAnalysis(p)
		return httpx.ActionResponse{Success: true}, nil
	}
}
