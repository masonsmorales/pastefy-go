package store

import (
	"reflect"
	"testing"
)

func TestUserTypes(t *testing.T) {
	tests := []struct {
		name      string
		user      *User
		userType  string
		admin     bool
		roleCheck bool
	}{
		{"nil user", nil, UserTypeUser, false, false},
		{"type unset", &User{ID: "a"}, UserTypeUser, false, true},
		{"type empty", &User{ID: "a", Type: Ptr("")}, UserTypeUser, false, true},
		{"user", &User{ID: "a", Type: Ptr(UserTypeUser)}, UserTypeUser, false, true},
		{"admin", &User{ID: "a", Type: Ptr(UserTypeAdmin)}, UserTypeAdmin, true, true},
		{"blocked", &User{ID: "a", Type: Ptr(UserTypeBlocked)}, UserTypeBlocked, false, false},
		{"awaiting access", &User{ID: "a", Type: Ptr(UserTypeAwaitingAccess)}, UserTypeAwaitingAccess, false, false},
		{"lower-case admin is not admin", &User{ID: "a", Type: Ptr("admin")}, "admin", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.user.UserType(); got != tt.userType {
				t.Errorf("UserType() = %q, want %q", got, tt.userType)
			}
			if got := tt.user.IsAdmin(); got != tt.admin {
				t.Errorf("IsAdmin() = %v, want %v", got, tt.admin)
			}
			if got := tt.user.RoleCheck(); got != tt.roleCheck {
				t.Errorf("RoleCheck() = %v, want %v", got, tt.roleCheck)
			}
		})
	}
}

func TestUserIsLocal(t *testing.T) {
	for provider, want := range map[string]bool{"LOCAL": true, "GOOGLE": false, "local": false, "": false} {
		u := &User{AuthProvider: Ptr(provider)}
		if u.IsLocal() != want {
			t.Errorf("IsLocal with %q = %v, want %v", provider, !want, want)
		}
	}
	if (&User{}).IsLocal() {
		t.Error("IsLocal true without a provider")
	}
}

func TestProviders(t *testing.T) {
	for _, p := range AuthProviders {
		if ProviderName(p.Enum) != p.Name || ProviderEnum(p.Name) != p.Enum {
			t.Errorf("provider %v doesn't round-trip", p)
		}
	}
	if ProviderName("FACEBOOK") != "" || ProviderEnum("facebook") != "" {
		t.Error("unknown provider mapped")
	}
	if ProviderName("google") != "" || ProviderEnum("GOOGLE") != "" {
		t.Error("provider names and enums are case-sensitive and not interchangeable")
	}
}

func TestAuthKeyPermissions(t *testing.T) {
	token := func(scopes *string) *AuthKey {
		return &AuthKey{Type: Ptr(AuthKeyAccessToken), Scopes: scopes}
	}
	tests := []struct {
		name string
		key  *AuthKey
		perm string
		want bool
	}{
		{"user session has everything", &AuthKey{Type: Ptr(AuthKeyUser)}, "pastes:write", true},
		{"api key has everything", &AuthKey{Type: Ptr(AuthKeyAPI)}, "admin:users", true},
		{"untyped key has everything", &AuthKey{}, "folders:read", true},
		{"empty permission always allowed", token(nil), "", true},
		{"token without scopes", token(nil), "pastes:read", false},
		{"token with empty scope list", token(Ptr("[]")), "pastes:read", false},
		{"token with broken scope JSON", token(Ptr("not json")), "pastes:read", false},
		{"exact scope", token(Ptr(`["pastes:read"]`)), "pastes:read", true},
		{"other action of the group", token(Ptr(`["pastes:read"]`)), "pastes:write", false},
		{"group scope covers actions", token(Ptr(`["pastes"]`)), "pastes:write", true},
		{"group scope covers the group", token(Ptr(`["pastes"]`)), "pastes", true},
		{"action scope doesn't cover the group", token(Ptr(`["pastes:read"]`)), "pastes", false},
		{"other group", token(Ptr(`["pastes"]`)), "folders:read", false},
		{"prefix of a group is not the group", token(Ptr(`["paste"]`)), "pastes:read", false},
		{"several scopes", token(Ptr(`["user:read","folders"]`)), "folders:delete", true},
		{"scope names are case-sensitive", token(Ptr(`["PASTES"]`)), "pastes:read", false},
		{"nested permission uses the first part as group", token(Ptr(`["a"]`)), "a:b:c", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.key.HasPermission(tt.perm); got != tt.want {
				t.Errorf("HasPermission(%q) = %v, want %v", tt.perm, got, tt.want)
			}
		})
	}
}

func TestAuthKeyHasAnyPermission(t *testing.T) {
	k := &AuthKey{Type: Ptr(AuthKeyAccessToken), Scopes: Ptr(`["pastes:read"]`)}
	tests := []struct {
		perms []string
		want  bool
	}{
		{nil, false},
		{[]string{"folders:read"}, false},
		{[]string{"folders:read", "pastes:read"}, true},
		{[]string{"pastes:read", "folders:read"}, true},
		{[]string{""}, true},
	}
	for _, tt := range tests {
		if got := k.HasAnyPermission(tt.perms...); got != tt.want {
			t.Errorf("HasAnyPermission(%v) = %v, want %v", tt.perms, got, tt.want)
		}
	}
	if (&AuthKey{Type: Ptr(AuthKeyUser)}).HasAnyPermission() {
		t.Error("HasAnyPermission() with no permissions is true")
	}
}

func TestAuthKeyScopes(t *testing.T) {
	k := NewAuthKey("user1", AuthKeyAccessToken)
	if len(Deref(k.Key)) != 60 || Deref(k.UserID) != "user1" || Deref(k.Type) != AuthKeyAccessToken {
		t.Fatalf("NewAuthKey = %+v", k)
	}
	if k.ScopeList() != nil {
		t.Errorf("new key has scopes %v", k.ScopeList())
	}
	if k.HasPermission("pastes:read") {
		t.Error("new access token has pastes:read")
	}
	k.AddScope("pastes:read")
	k.AddScope("folders")
	if got := k.ScopeList(); !reflect.DeepEqual(got, []string{"pastes:read", "folders"}) {
		t.Errorf("ScopeList = %v", got)
	}
	if Deref(k.Scopes) != `["pastes:read","folders"]` {
		t.Errorf("Scopes JSON = %s", Deref(k.Scopes))
	}
	if !k.HasPermission("pastes:read") || !k.HasPermission("folders:write") || k.HasPermission("pastes:write") {
		t.Error("permissions don't follow the added scopes")
	}
	// Scopes with JSON-special characters stay intact
	k.AddScope(`we"ird`)
	if got := k.ScopeList(); got[2] != `we"ird` {
		t.Errorf("scope with a quote = %q", got[2])
	}
	broken := &AuthKey{Scopes: Ptr("{")}
	broken.AddScope("x")
	if !reflect.DeepEqual(broken.ScopeList(), []string{"x"}) {
		t.Errorf("AddScope over broken JSON = %v", broken.ScopeList())
	}
	if a, b := NewAuthKey("u", AuthKeyUser), NewAuthKey("u", AuthKeyUser); *a.Key == *b.Key {
		t.Error("two keys share a value")
	}
}

func TestPasteVisibility(t *testing.T) {
	tests := []struct {
		name       string
		visibility *string
		get        string
		private    bool
		public     bool
	}{
		{"unset counts as unlisted", nil, VisibilityUnlisted, false, false},
		{"empty counts as unlisted", Ptr(""), VisibilityUnlisted, false, false},
		{"unlisted", Ptr(VisibilityUnlisted), VisibilityUnlisted, false, false},
		{"public", Ptr(VisibilityPublic), VisibilityPublic, false, true},
		{"private", Ptr(VisibilityPrivate), VisibilityPrivate, true, false},
		{"lower case is neither", Ptr("private"), "private", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Paste{Visibility: tt.visibility}
			if got := p.GetVisibility(); got != tt.get {
				t.Errorf("GetVisibility() = %q, want %q", got, tt.get)
			}
			if p.IsPrivate() != tt.private || p.IsPublic() != tt.public {
				t.Errorf("IsPrivate=%v IsPublic=%v, want %v %v", p.IsPrivate(), p.IsPublic(), tt.private, tt.public)
			}
		})
	}
}

func TestPasteOwnedBy(t *testing.T) {
	owner := &User{ID: "owner123"}
	tests := []struct {
		name string
		p    *Paste
		u    *User
		want bool
	}{
		{"owner", &Paste{UserID: Ptr("owner123")}, owner, true},
		{"other user", &Paste{UserID: Ptr("owner123")}, &User{ID: "other456"}, false},
		{"signed out", &Paste{UserID: Ptr("owner123")}, nil, false},
		{"anonymous paste", &Paste{}, owner, false},
		{"anonymous paste, signed out", &Paste{}, nil, false},
		{"admin is not the owner", &Paste{UserID: Ptr("owner123")}, &User{ID: "admin789", Type: Ptr(UserTypeAdmin)}, false},
		{"ids compared exactly", &Paste{UserID: Ptr("OWNER123")}, owner, false},
	}
	for _, tt := range tests {
		if got := tt.p.OwnedBy(tt.u); got != tt.want {
			t.Errorf("%s: OwnedBy = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestPasteTypeHelpers(t *testing.T) {
	tests := []struct {
		name      string
		p         Paste
		typ       string
		file      bool
		storage   string
		encrypted bool
	}{
		{"defaults", Paste{}, PasteTypePaste, false, StorageDatabase, false},
		{"empty strings", Paste{Type: Ptr(""), StorageType: Ptr("")}, PasteTypePaste, false, StorageDatabase, false},
		{"file", Paste{Type: Ptr(PasteTypeFile)}, PasteTypeFile, true, StorageDatabase, false},
		{"multi", Paste{Type: Ptr(PasteTypeMultiPaste), StorageType: Ptr(StorageS3)}, PasteTypeMultiPaste, false, StorageS3, false},
		{"encrypted", Paste{Encrypted: Ptr(true), StorageType: Ptr(StorageHTTP)}, PasteTypePaste, false, StorageHTTP, true},
		{"not encrypted", Paste{Encrypted: Ptr(false)}, PasteTypePaste, false, StorageDatabase, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.p.GetType() != tt.typ || tt.p.IsFile() != tt.file || tt.p.GetStorageType() != tt.storage || tt.p.IsEncrypted() != tt.encrypted {
				t.Errorf("GetType=%q IsFile=%v GetStorageType=%q IsEncrypted=%v", tt.p.GetType(), tt.p.IsFile(), tt.p.GetStorageType(), tt.p.IsEncrypted())
			}
		})
	}
}

func TestSetContentAndFileMetadata(t *testing.T) {
	p := &Paste{StorageType: Ptr(StorageS3), cachedContents: Ptr("stale")}
	p.SetContent("héllo") // 6 bytes
	if p.RawContent() != "héllo" || Deref(p.Length) != 6 || p.GetStorageType() != StorageDatabase || p.cachedContents != nil {
		t.Errorf("after SetContent: %+v", p)
	}
	if Deref(p.Hash) != SHA256Hex([]byte("héllo")) {
		t.Errorf("hash %s", Deref(p.Hash))
	}
	p.SetContent("")
	if Deref(p.Length) != 0 || Deref(p.Hash) != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("empty content: length %d hash %s", Deref(p.Length), Deref(p.Hash))
	}
	if (&Paste{}).RawContent() != "" {
		t.Error("RawContent of nil content not empty")
	}

	for _, tt := range []struct {
		size int64
		want int
	}{{0, 0}, {1234, 1234}, {2147483647, 2147483647}, {2147483648, 2147483647}, {1 << 40, 2147483647}} {
		f := &Paste{Content: Ptr("old"), StorageType: Ptr(StorageS3)}
		f.SetFileMetadata(tt.size, "abc")
		if Deref(f.Length) != tt.want || Deref(f.Hash) != "abc" || f.RawContent() != "" || f.GetStorageType() != StorageDatabase {
			t.Errorf("SetFileMetadata(%d): length %d hash %s content %q storage %s", tt.size, Deref(f.Length), Deref(f.Hash), f.RawContent(), f.GetStorageType())
		}
	}
}
