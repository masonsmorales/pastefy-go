package api

import (
	"strings"

	"github.com/masonsmorales/pastefy-go/internal/httpx"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// permit mirrors the Java authKey.checkPermission(...) calls: a request made with a key must hold at least one of
// the permissions. Only access tokens have limited scopes; browser sessions and API keys hold every permission.
func permit(c *httpx.Ctx, permissions ...string) error {
	if c.AuthKey != nil && !c.AuthKey.HasAnyPermission(permissions...) {
		return httpx.PermissionsDenied()
	}
	return nil
}

// appInfoResponse is GET /api/v2/app/info.
type appInfoResponse struct {
	CustomLogo             *string           `json:"custom_logo,omitempty"`
	CustomName             *string           `json:"custom_name,omitempty"`
	AIEnabled              bool              `json:"ai_enabled"`
	AnalyticsEnabled       bool              `json:"analytics_enabled"`
	CustomFooter           map[string]string `json:"custom_footer"`
	LoginRequiredForRead   bool              `json:"login_required_for_read"`
	LoginRequiredForCreate bool              `json:"login_required_for_create"`
	EncryptionIsDefault    bool              `json:"encryption_is_default"`
	PublicPastesEnabled    bool              `json:"public_pastes_enabled"`
	// FileUploadMaxSize is the largest upload in bytes; 0 when uploads are off.
	FileUploadMaxSize int64 `json:"file_upload_max_size"`
	// RememberMeDays is how long "Remember me" keeps someone signed in.
	RememberMeDays int64 `json:"remember_me_days"`
	// AnonymousTagEditing reports whether signed-out visitors may edit tags on public pastes.
	AnonymousTagEditing bool `json:"anonymous_tag_editing"`
}

func (h *handlers) appInfo(c *httpx.Ctx) (any, error) {
	a := h.a
	r := &appInfoResponse{
		AIEnabled:              a.AIEnabled,
		AnalyticsEnabled:       a.AnalyticsEnabled,
		LoginRequiredForRead:   a.LoginRequiredForRead,
		LoginRequiredForCreate: a.LoginRequiredForCreate,
		EncryptionIsDefault:    strings.ToLower(a.Cfg.Get("pastefy.encryption.default", "false")) == "true",
		PublicPastesEnabled:    a.PublicPastesEnabled,
		RememberMeDays:         a.Sessions.RememberDays(),
		AnonymousTagEditing:    a.AnonymousTagEditing,
		CustomFooter:           parseFooter(a.Cfg.Get("pastefy.info.custom.footer", "")),
	}
	if v, ok := a.Cfg.Lookup("pastefy.info.custom.logo"); ok {
		r.CustomLogo = &v
	}
	if v, ok := a.Cfg.Lookup("pastefy.info.custom.name"); ok {
		r.CustomName = &v
	}
	if a.Files.Enabled() {
		r.FileUploadMaxSize = a.Files.MaxSize()
	}
	return r, nil
}

// parseFooter reads PASTEFY_INFO_CUSTOM_FOOTER ("Name=https://link,Other=https://other") into footer links, the
// way the Java server did: entries without "=" are skipped, and only the text up to a second "=" is the link.
// An entry with nothing after "=" made the Java server fail every app info request; here its link is empty.
func parseFooter(s string) map[string]string {
	out := map[string]string{}
	for _, entry := range strings.Split(s, ",") {
		if !strings.Contains(entry, "=") {
			continue
		}
		parts := strings.Split(entry, "=")
		value := ""
		if len(parts) > 1 {
			value = parts[1]
		}
		out[parts[0]] = value
	}
	return out
}

// statsResponse is GET /api/v2/app/stats. The Java server wrote the S3 count as "s3pastes" (its JSON mapper
// ignored the @SerializedName("s3_pastes") annotation), which the web app reads, so that name is kept.
type statsResponse struct {
	CreatedPastes  int    `json:"created_pastes"`
	LoggedInPastes int    `json:"logged_in_pastes"`
	UserCount      int    `json:"user_count"`
	TagCount       int    `json:"tag_count"`
	FolderCount    int    `json:"folder_count"`
	IndexedPastes  *int64 `json:"indexed_pastes,omitempty"`
	S3Pastes       *int   `json:"s3pastes,omitempty"`
	// DatabasePastes was never filled in by the Java server, so it never appears; kept for the field list.
	DatabasePastes *int `json:"database_pastes,omitempty"`
}

func (h *handlers) stats(c *httpx.Ctx) (any, error) {
	a := h.a
	// Anyone with PASTEFY_PUBLIC_STATS=true; otherwise admins and keys with stats:read (every key that isn't an
	// access token holds it, so any signed-in user may read the stats, as on the Java server)
	if !a.Cfg.Bool("pastefy.publicstats", false) &&
		(c.AuthKey == nil || !c.AuthKey.HasPermission("stats:read")) &&
		(c.User == nil || c.User.UserType() != store.UserTypeAdmin) {
		return nil, httpx.PermissionsDenied()
	}
	db := a.DB
	r := &statsResponse{
		CreatedPastes:  db.Count("SELECT COUNT(*) FROM `pastefy_pastes`"),
		LoggedInPastes: db.Count("SELECT COUNT(*) FROM `pastefy_pastes` WHERE `user_id` IS NOT NULL"),
		UserCount:      db.Count("SELECT COUNT(*) FROM `pastefy_users`"),
		TagCount:       db.Count("SELECT COUNT(*) FROM `pastefy_tag_listing`"),
		FolderCount:    db.Count("SELECT COUNT(*) FROM `pastefy_folder`"),
		S3Pastes:       store.Ptr(db.Count("SELECT COUNT(*) FROM `pastefy_pastes` WHERE `storage_type` = ?", store.StorageS3)),
	}
	if a.CountIndexedPastes != nil {
		n, err := a.CountIndexedPastes()
		if err != nil {
			return nil, err
		}
		r.IndexedPastes = &n
	}
	return r, nil
}
