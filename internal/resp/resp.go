// Package resp builds the JSON responses that several endpoints share (pastes, folders, users). Field names and
// the rule that null fields are left out match the Java server.
package resp

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
	"github.com/masonsmorales/pastefy-go/internal/timefmt"
)

// PublicUser is a user as anyone may see them.
type PublicUser struct {
	ID          string  `json:"id"`
	Name        *string `json:"name,omitempty"`
	Avatar      *string `json:"avatar,omitempty"`
	DisplayName *string `json:"display_name,omitempty"`
}

// NewPublicUser builds a PublicUser.
func NewPublicUser(u *store.User) *PublicUser {
	if u == nil {
		return nil
	}
	return &PublicUser{ID: u.ID, Name: u.UniqueName, Avatar: u.Avatar, DisplayName: u.Name}
}

// FileInfo describes the uploaded file of a FILE paste.
type FileInfo struct {
	Name        *string `json:"name,omitempty"`
	Size        int64   `json:"size"`
	ContentType *string `json:"content_type,omitempty"`
	// Previewable is true for raster images (PNG, JPEG, GIF, WebP, checked by content) the paste page may show.
	Previewable bool    `json:"previewable"`
	SHA256      *string `json:"sha256,omitempty"`
	DownloadURL string  `json:"download_url"`
}

// AIInfo is the AI summary of a paste.
type AIInfo struct {
	Dangerous         bool            `json:"dangerous"`
	SuggestedFilename *string         `json:"suggested_filename,omitempty"`
	Warnings          json.RawMessage `json:"warnings,omitempty"`
	Tags              json.RawMessage `json:"tags,omitempty"`
	Description       *string         `json:"description,omitempty"`
}

// NewAIInfo builds an AIInfo.
func NewAIInfo(i *store.PasteAIInfo) *AIInfo {
	if i == nil {
		return nil
	}
	r := &AIInfo{Dangerous: store.Deref(i.Dangerous), SuggestedFilename: i.SuggestedFilename, Description: i.Description}
	if i.WarningsJSON != nil && json.Valid([]byte(*i.WarningsJSON)) {
		r.Warnings = json.RawMessage(*i.WarningsJSON)
	}
	if i.TagsJSON != nil && json.Valid([]byte(*i.TagsJSON)) {
		r.Tags = json.RawMessage(*i.TagsJSON)
	}
	return r
}

// Paste is a paste in API responses.
type Paste struct {
	Exists     bool        `json:"exists"`
	ID         string      `json:"id,omitempty"`
	Content    *string     `json:"content,omitempty"`
	Title      *string     `json:"title,omitempty"`
	Encrypted  bool        `json:"encrypted"`
	Folder     *string     `json:"folder,omitempty"`
	UserID     *string     `json:"user_id,omitempty"`
	Visibility *string     `json:"visibility,omitempty"`
	ForkedFrom *string     `json:"forked_from,omitempty"`
	RawURL     string      `json:"raw_url,omitempty"`
	Type       *string     `json:"type,omitempty"`
	CreatedAt  *string     `json:"created_at,omitempty"` // ISO-8601 instant in UTC
	ExpireAt   *string     `json:"expire_at,omitempty"`
	Tags       []string    `json:"tags,omitempty"`
	User       *PublicUser `json:"user,omitempty"`
	Starred    *bool       `json:"starred,omitempty"`
	AIInfo     *AIInfo     `json:"ai_info,omitempty"`
	File       *FileInfo   `json:"file,omitempty"`

	// FromIndex marks a paste read from Elasticsearch, whose responses have no tags (as in the Java server).
	FromIndex bool `json:"-"`
}

// MarshalJSON writes "tags" (as [] when empty) for every existing paste read from the database, as the Java
// server did.
func (r Paste) MarshalJSON() ([]byte, error) {
	type plain Paste
	out := struct {
		plain
		Tags *[]string `json:"tags,omitempty"`
	}{plain: plain(r)}
	if r.Exists && !r.FromIndex {
		tags := r.Tags
		if tags == nil {
			tags = []string{}
		}
		out.Tags = &tags
	} else if len(r.Tags) > 0 {
		out.Tags = &r.Tags
	}
	return json.Marshal(out)
}

// NewPaste builds the response for a paste. currentUser and fetchStar add "starred"; fetchUser adds the owner.
func NewPaste(a *app.App, p *store.Paste, currentUser *store.User, fetchStar, fetchUser bool) *Paste {
	if p == nil {
		return &Paste{}
	}
	s := a.Store
	r := &Paste{
		Exists:     true,
		ID:         p.Key,
		RawURL:     a.Cfg.ServerName() + "/" + p.Key + "/raw",
		Title:      p.Title,
		CreatedAt:  timefmt.ISOPtr(p.CreatedAt),
		ExpireAt:   timefmt.ISOPtr(p.ExpireAt),
		Encrypted:  p.IsEncrypted(),
		UserID:     p.UserID,
		ForkedFrom: VisibleOriginal(a, p.ForkedFrom, currentUser),
		Visibility: store.Ptr(p.GetVisibility()),
		Folder:     p.Folder,
		Type:       p.Type,
		Tags:       s.Tags(p),
	}
	content := s.Content(p, true)
	if p.Content != nil || content != "" {
		r.Content = &content
	}
	if p.IsFile() {
		if f := s.PasteFileFor(p.Key); f != nil {
			ct := f.ContentType
			if f.DetectedType != nil {
				ct = f.DetectedType
			}
			r.File = &FileInfo{
				Name: f.FileName, Size: store.Deref(f.Size), ContentType: ct, Previewable: f.DetectedType != nil,
				SHA256: f.SHA256, DownloadURL: a.Cfg.ServerName() + "/api/v2/paste/" + p.Key + "/file",
			}
		}
	}
	if fetchUser && p.UserID != nil {
		if u := s.UserByID(*p.UserID); u != nil {
			r.User = NewPublicUser(u)
		}
	}
	if currentUser != nil && fetchStar {
		r.Starred = store.Ptr(s.HasStarred(currentUser, p))
	}
	return r
}

// VisibleOriginal is the key of the paste a fork was made from, when the viewer may know it: a fork of an Unlisted
// or Private paste would otherwise hand anyone the original's link. It is given when the original is Public, and to
// the original's owner and admins; nil otherwise, and when the original is gone.
func VisibleOriginal(a *app.App, originalKey *string, viewer *store.User) *string {
	if originalKey == nil {
		return nil
	}
	original := a.Store.PasteByKey(*originalKey)
	if original == nil {
		return nil
	}
	if original.IsPublic() || viewer.IsAdmin() || original.OwnedBy(viewer) {
		return originalKey
	}
	return nil
}

// ShortenContent cuts content longer than 303 characters to its first 300 and "...".
func (r *Paste) ShortenContent() *Paste {
	if r.Content != nil && utf8.RuneCountInString(*r.Content) > 303 {
		c := string([]rune(*r.Content)[:300]) + "..."
		r.Content = &c
	}
	return r
}

// PasteFor builds a paste response for a request: shorten_content=true shortens the content and
// with_ai_analysis=true adds the AI summary. fetchStar and fetchUser are as for NewPaste.
func PasteFor(a *app.App, c *httpx.Ctx, p *store.Paste, fetchStar, fetchUser bool) *Paste {
	return PasteForViewer(a, c, p, c.User, fetchStar, fetchUser)
}

// PasteForViewer is PasteFor with the viewer given (for example nil for a key that reads like a signed-out visitor).
func PasteForViewer(a *app.App, c *httpx.Ctx, p *store.Paste, viewer *store.User, fetchStar, fetchUser bool) *Paste {
	r := NewPaste(a, p, viewer, fetchStar, fetchUser)
	if strings.EqualFold(c.Query("shorten_content"), "true") {
		r.ShortenContent()
	}
	if strings.EqualFold(c.Query("with_ai_analysis"), "true") {
		if info := a.Store.AIInfo(p); info != nil {
			r.AIInfo = NewAIInfo(info)
		}
	}
	return r
}

// Folder is a folder in API responses.
type Folder struct {
	Exists   bool      `json:"exists"`
	ID       *string   `json:"id,omitempty"`
	Name     *string   `json:"name,omitempty"`
	UserID   *string   `json:"user_id,omitempty"`
	Children []*Folder `json:"children,omitempty"`
	Pastes   []*Paste  `json:"pastes,omitempty"`
	Created  *string   `json:"created,omitempty"`
}

// MarshalJSON writes "children" and "pastes" (as [] when empty) whenever they were fetched, as the Java server did.
func (r Folder) MarshalJSON() ([]byte, error) {
	type plain Folder
	out := struct {
		plain
		Children *[]*Folder `json:"children,omitempty"`
		Pastes   *[]*Paste  `json:"pastes,omitempty"`
	}{plain: plain(r)}
	if r.Children != nil {
		out.Children = &r.Children
	}
	if r.Pastes != nil {
		out.Pastes = &r.Pastes
	}
	return json.Marshal(out)
}

// NewFolder builds a folder response. With fetchChildren, children (and with fetchSubChildren their children) are
// added; with fetchPastes the pastes too (private ones only when showPrivate).
func NewFolder(a *app.App, f *store.Folder, fetchChildren, fetchSubChildren, fetchPastes, showPrivate bool) *Folder {
	return NewFolderFor(a, f, fetchChildren, fetchSubChildren, fetchPastes, showPrivate, true)
}

// NewFolderFor is NewFolder with showUnlisted: false for visitors other than the folder's owner and admins, who see
// only the Public pastes in it (an Unlisted paste is only for people who have its link).
func NewFolderFor(a *app.App, f *store.Folder, fetchChildren, fetchSubChildren, fetchPastes, showPrivate, showUnlisted bool) *Folder {
	if f == nil {
		return &Folder{}
	}
	created := timefmt.ISO(f.CreatedAt)
	r := &Folder{Exists: true, ID: f.Key, Name: f.Name, UserID: f.UserID, Created: &created}
	if fetchChildren {
		r.Children = []*Folder{}
		for _, child := range a.Store.ChildFolders(f) {
			r.Children = append(r.Children, NewFolderFor(a, child, fetchSubChildren, fetchSubChildren, fetchPastes, showPrivate, showUnlisted))
		}
		if fetchPastes {
			r.Pastes = []*Paste{}
			for _, p := range a.Store.FolderPastesFor(f, showPrivate, showUnlisted) {
				r.Pastes = append(r.Pastes, NewPaste(a, p, nil, false, false))
			}
		}
	}
	return r
}

// FolderTree returns a user's top-level folders with their children.
func FolderTree(a *app.App, userID string, fetchChildren, fetchSubChildren, fetchPastes bool) []*Folder {
	out := []*Folder{}
	for _, f := range a.Store.RootFolders(userID) {
		out = append(out, NewFolder(a, f, fetchChildren, fetchSubChildren, fetchPastes, true))
	}
	return out
}

// User is the signed-in user (GET /api/v2/user), with the sign-in options the web app shows.
type User struct {
	LoggedIn             bool     `json:"logged_in"`
	ID                   *string  `json:"id,omitempty"`
	Name                 *string  `json:"name,omitempty"`
	DisplayName          *string  `json:"display_name,omitempty"`
	Color                *string  `json:"color,omitempty"`
	ProfilePicture       *string  `json:"profile_picture,omitempty"`
	AuthType             *string  `json:"auth_type,omitempty"`
	AuthTypes            []string `json:"auth_types"`
	LocalAuthEnabled     bool     `json:"local_auth_enabled"`
	RegistrationEnabled  bool     `json:"registration_enabled"`
	PasswordResetEnabled bool     `json:"password_reset_enabled"`
	Email                *string  `json:"email,omitempty"` // own address, local accounts only
	Type                 *string  `json:"type,omitempty"`
	TimeZone             *string  `json:"time_zone,omitempty"`
}

// NewUser builds the response for the signed-in user (u may be nil).
func NewUser(a *app.App, u *store.User) *User {
	r := &User{
		AuthTypes:            append([]string{}, a.OAuthProviders...),
		LocalAuthEnabled:     a.LocalAuthEnabled,
		RegistrationEnabled:  a.LocalRegistrationEnabled,
		PasswordResetEnabled: a.PasswordResetEnabled(),
	}
	if u == nil {
		return r
	}
	r.LoggedIn = true
	r.ID = &u.ID
	r.Name = u.UniqueName
	r.DisplayName = u.Name
	if name := store.ProviderName(store.Deref(u.AuthProvider)); name != "" {
		r.AuthType = &name
	}
	r.Color = store.Ptr("#f52966")
	r.ProfilePicture = u.Avatar
	r.Type = store.Ptr(u.UserType())
	r.TimeZone = u.TimeZone
	if u.IsLocal() {
		r.Email = u.Email
	}
	return r
}
