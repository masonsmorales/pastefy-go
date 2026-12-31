package store

import "time"

// Enum values, stored as text exactly as the Java server stored them.
const (
	VisibilityUnlisted = "UNLISTED"
	VisibilityPublic   = "PUBLIC"
	VisibilityPrivate  = "PRIVATE"

	PasteTypePaste      = "PASTE"
	PasteTypeMultiPaste = "MULTI_PASTE"
	PasteTypeFile       = "FILE"

	StorageDatabase = "DATABASE"
	StorageS3       = "S3"
	StorageHTTP     = "HTTP"

	UserTypeUser           = "USER"
	UserTypeAdmin          = "ADMIN"
	UserTypeBlocked        = "BLOCKED"
	UserTypeAwaitingAccess = "AWAITING_ACCESS"

	AuthKeyAPI         = "API"
	AuthKeyUser        = "USER"
	AuthKeyAccessToken = "ACCESS_TOKEN"

	JobTypePasteAIInfo = "PASTE_AI_INFO"
	JobPending         = "PENDING"
	JobRunning         = "RUNNING"
	JobDone            = "DONE"
	JobFailed          = "FAILED"
)

// Authentication providers: the stored enum value and the provider's name in URLs and API responses.
var AuthProviders = []struct{ Enum, Name string }{
	{"INTERAAPPS", "interaapps"},
	{"GOOGLE", "google"},
	{"GITHUB", "github"},
	{"TWITCH", "twitch"},
	{"OIDC", "oidc"},
	{"DISCORD", "discord"},
	{"MICROSOFT", "microsoft"},
	{"LOCAL", "local"},
}

// ProviderName turns a stored provider ("GOOGLE") into its name ("google").
func ProviderName(enum string) string {
	for _, p := range AuthProviders {
		if p.Enum == enum {
			return p.Name
		}
	}
	return ""
}

// ProviderEnum turns a provider name ("google") into its stored value ("GOOGLE").
func ProviderEnum(name string) string {
	for _, p := range AuthProviders {
		if p.Name == name {
			return p.Enum
		}
	}
	return ""
}

// User is a row of pastefy_users.
type User struct {
	ID           string    `db:"id,pk"`
	Name         *string   `db:"name"`
	UniqueName   *string   `db:"unique_name"`
	Email        *string   `db:"email"`
	Avatar       *string   `db:"avatar"`
	AuthID       *string   `db:"auth_id"`
	AuthProvider *string   `db:"auth_provider"`
	Type         *string   `db:"type"`
	PasswordHash *string   `db:"password_hash"` // Argon2id hash for local accounts; never sent to clients
	TimeZone     *string   `db:"time_zone"`     // IANA zone picked in account settings; nil follows the browser
	CreatedAt    time.Time `db:"created_at"`
	UpdatedAt    time.Time `db:"updated_at"`
}

// UserType returns the account type, USER when unset.
func (u *User) UserType() string {
	if u == nil || u.Type == nil || *u.Type == "" {
		return UserTypeUser
	}
	return *u.Type
}

// IsAdmin reports whether the user is an admin.
func (u *User) IsAdmin() bool { return u != nil && u.Type != nil && *u.Type == UserTypeAdmin }

// RoleCheck is false for blocked accounts and accounts waiting for access.
func (u *User) RoleCheck() bool {
	if u == nil {
		return false
	}
	t := Deref(u.Type)
	return t != UserTypeAwaitingAccess && t != UserTypeBlocked
}

// IsLocal reports whether the account signs in with a username and password.
func (u *User) IsLocal() bool { return Deref(u.AuthProvider) == "LOCAL" }

// AuthKey is a row of pastefy_auth_keys: a browser session, an API key or an access token.
type AuthKey struct {
	ID           int        `db:"id,auto"`
	Key          *string    `db:"key"`
	AccessToken  *string    `db:"access_token"`
	RefreshToken *string    `db:"refresh_token"`
	UserID       *string    `db:"user_id"`
	Type         *string    `db:"type"`
	Scopes       *string    `db:"scopes"`       // JSON array of scope names, for ACCESS_TOKEN keys
	Remember     *bool      `db:"remember"`     // browser sessions: "Remember me" was ticked
	ExpiresAt    *time.Time `db:"expires_at"`   // browser sessions: absolute end
	LastUsedAt   *time.Time `db:"last_used_at"` // browser sessions: last use, updated at most once a minute
	CreatedAt    time.Time  `db:"created_at"`
	UpdatedAt    time.Time  `db:"updated_at"`
}

// Folder is a row of pastefy_folder.
type Folder struct {
	ID        int       `db:"id,auto"`
	Key       *string   `db:"key"`
	Name      *string   `db:"name"`
	UserID    *string   `db:"user_id"`
	Parent    *string   `db:"parent"` // key of the parent folder
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// Notification is a row of pastefy_notification.
type Notification struct {
	ID          int       `db:"id,auto"`
	Message     *string   `db:"message"`
	UserID      *string   `db:"user_id"`
	URL         *string   `db:"url"`
	AlreadyRead *bool     `db:"already_read"`
	Received    *bool     `db:"received"`
	CreatedAt   time.Time `db:"created_at"`
	UpdatedAt   time.Time `db:"updated_at"`
}

// PasswordResetCode is a one-time reset code for a local account. Only a SHA-256 hash of the code is stored.
type PasswordResetCode struct {
	ID        int        `db:"id,auto"`
	UserID    *string    `db:"user_id"`
	CodeHash  *string    `db:"code_hash"`
	ExpiresAt *time.Time `db:"expires_at"`
	Attempts  *int       `db:"attempts"`
	CreatedAt time.Time  `db:"created_at"`
	UpdatedAt time.Time  `db:"updated_at"`
}

// Paste is a row of pastefy_pastes.
type Paste struct {
	Folder           *string    `db:"folder"`
	ExpireAt         *time.Time `db:"expire_at"`
	CreatedAt        *time.Time `db:"created_at"`
	UpdatedAt        *time.Time `db:"updated_at"`
	ID               int        `db:"id,auto"`
	Key              string     `db:"key"`
	Title            *string    `db:"title"`
	Content          *string    `db:"content"` // text, or a storage reference when StorageType isn't DATABASE
	UserID           *string    `db:"user_id"`
	ForkedFrom       *string    `db:"forked_from"`
	Encrypted        *bool      `db:"encrypted"`
	Type             *string    `db:"type"`
	Visibility       *string    `db:"visibility"`
	StorageType      *string    `db:"storage_type"`
	Version          *int       `db:"version"`
	IndexedInElastic *bool      `db:"indexed_in_elastic"`
	Length           *int       `db:"length"`
	Hash             *string    `db:"hash"`

	cachedContents *string
}

// GetVisibility returns the visibility; an unset value counts as UNLISTED, as in the Java server.
func (p *Paste) GetVisibility() string {
	if p.Visibility == nil || *p.Visibility == "" {
		return VisibilityUnlisted
	}
	return *p.Visibility
}

// IsPrivate reports whether only the owner may see the paste.
func (p *Paste) IsPrivate() bool { return Deref(p.Visibility) == VisibilityPrivate }

// IsPublic reports whether the paste is listed publicly.
func (p *Paste) IsPublic() bool { return Deref(p.Visibility) == VisibilityPublic }

// GetType returns the paste type, PASTE when unset.
func (p *Paste) GetType() string {
	if p.Type == nil || *p.Type == "" {
		return PasteTypePaste
	}
	return *p.Type
}

// IsFile reports whether the paste is an uploaded file.
func (p *Paste) IsFile() bool { return Deref(p.Type) == PasteTypeFile }

// GetStorageType returns where the content lives, DATABASE when unset.
func (p *Paste) GetStorageType() string {
	if p.StorageType == nil || *p.StorageType == "" {
		return StorageDatabase
	}
	return *p.StorageType
}

// IsEncrypted reports whether the content was encrypted in the browser.
func (p *Paste) IsEncrypted() bool { return Deref(p.Encrypted) }

// OwnedBy reports whether the paste belongs to the user.
func (p *Paste) OwnedBy(u *User) bool { return u != nil && p.UserID != nil && *p.UserID == u.ID }

// PasteAIInfo is a row of pastefy_paste_ai_info.
type PasteAIInfo struct {
	PasteID            int        `db:"paste_id,pk"`
	SourcePasteVersion *int       `db:"source_paste_version"`
	PromptVersion      *int       `db:"prompt_version"`
	Provider           *string    `db:"provider"`
	Model              *string    `db:"model"`
	Description        *string    `db:"description"`
	TagsJSON           *string    `db:"tags_json"`
	WarningsJSON       *string    `db:"warnings_json"`
	Dangerous          *bool      `db:"dangerous"`
	MaxSeverity        *int       `db:"max_severity"`
	SuggestedFilename  *string    `db:"suggested_filename"`
	GeneratedAt        *time.Time `db:"generated_at"`
	CreatedAt          time.Time  `db:"created_at"`
	UpdatedAt          time.Time  `db:"updated_at"`
}

// PasteComment is a row of pastefy_paste_comments.
type PasteComment struct {
	ID        int       `db:"id,auto"`
	Paste     *string   `db:"paste"`
	UserID    *string   `db:"user_id"`
	Content   *string   `db:"content"`
	ParentID  *int      `db:"parent_id"`
	LineFrom  *int      `db:"line_from"`
	LineTo    *int      `db:"line_to"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// PasteFile is the uploaded file behind a paste of type FILE. The bytes live in the upload directory under a path
// built from the paste key only; the uploader's file name is kept for display and downloads.
type PasteFile struct {
	ID           int       `db:"id,auto"`
	Paste        *string   `db:"paste"`
	FileName     *string   `db:"file_name"`
	ContentType  *string   `db:"content_type"`  // what the uploader's browser declared; shown only
	DetectedType *string   `db:"detected_type"` // found from the first bytes; only these raster types are shown inline
	Size         *int64    `db:"size"`
	SHA256       *string   `db:"sha256"`
	StoragePath  *string   `db:"storage_path"` // relative to the upload directory
	CreatedAt    time.Time `db:"created_at"`
	UpdatedAt    time.Time `db:"updated_at"`
}

// PasteStar is a row of pastefy_paste_stars.
type PasteStar struct {
	ID     int     `db:"id,auto"`
	Paste  *string `db:"paste"`
	UserID *string `db:"user_id"`
}

// PasteTag is a row of pastefy_paste_tags.
type PasteTag struct {
	ID    int     `db:"id,auto"`
	Paste *string `db:"paste"`
	Tag   *string `db:"tag"`
}

// SharedPaste is a row of pastefy_shared_pastes.
type SharedPaste struct {
	ID        int       `db:"id,auto"`
	UserID    *string   `db:"user_id"`
	TargetID  *string   `db:"target_id"`
	Paste     *string   `db:"paste"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// PublicPasteEngagement is a row of pastefy_public_paste_engagements.
type PublicPasteEngagement struct {
	ID        int       `db:"id,auto"`
	PasteID   *int      `db:"paste_id"`
	Score     *int      `db:"score"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// TagListing is a row of pastefy_tag_listing.
type TagListing struct {
	Tag         string  `db:"tag,pk"`
	DisplayName *string `db:"display_name"`
	ImageURL    *string `db:"image_url"`
	Description *string `db:"description"`
	Website     *string `db:"website"`
	Icon        *string `db:"icon"`
	PasteCount  *int    `db:"paste_count"`
}

// BackgroundJob is a row of pastefy_background_jobs.
type BackgroundJob struct {
	Key           string     `db:"key,pk"`
	Type          *string    `db:"type"`
	EntityID      *int       `db:"entity_id"`
	SourceVersion *int       `db:"source_version"`
	PromptVersion *int       `db:"prompt_version"`
	Status        *string    `db:"status"`
	Attempts      *int       `db:"attempts"`
	AvailableAt   *time.Time `db:"available_at"`
	LeaseUntil    *time.Time `db:"lease_until"`
	LeaseToken    *string    `db:"lease_token"`
	LastError     *string    `db:"last_error"`
	CreatedAt     time.Time  `db:"created_at"`
	UpdatedAt     time.Time  `db:"updated_at"`
}

// ElasticPendingDelete is a deleted paste whose removal from Elasticsearch failed. The paste row is already gone, so
// this keeps the ID until a retry removes the search copy (pastefy_elastic_pending_deletes).
type ElasticPendingDelete struct {
	ID        int       `db:"id,auto"`
	PasteID   int       `db:"paste_id"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}
