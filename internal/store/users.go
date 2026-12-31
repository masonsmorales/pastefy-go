package store

import (
	"encoding/json"
	"log"
	"strings"
)

// NewUser returns an unsaved user with a random, unused 8-character id.
func (s *Store) NewUser() *User {
	for {
		id := RandomString(8)
		if s.DB.Count("SELECT COUNT(*) FROM `pastefy_users` WHERE `id` = ?", id) == 0 {
			return &User{ID: id, Type: Ptr(UserTypeUser)}
		}
	}
}

// UserByID returns the user, or nil.
func (s *Store) UserByID(id string) *User {
	if id == "" {
		return nil
	}
	var u User
	if err := s.DB.Get(&u, "SELECT * FROM `pastefy_users` WHERE `id` = ? LIMIT 1", id); err != nil {
		return nil
	}
	return &u
}

// UserByName returns the user with the unique name (username), or nil.
func (s *Store) UserByName(name string) *User {
	var u User
	if err := s.DB.Get(&u, "SELECT * FROM `pastefy_users` WHERE `unique_name` = ? LIMIT 1", name); err != nil {
		return nil
	}
	return &u
}

// Users runs a query on pastefy_users; where starts with "WHERE" or "ORDER" or is empty.
func (s *Store) Users(where string, args ...any) []*User {
	var out []*User
	if err := s.DB.Select(&out, "SELECT * FROM `pastefy_users` "+where, args...); err != nil {
		log.Printf("user query failed: %v", err)
	}
	return out
}

// SaveUser inserts a new user (CreatedAt zero) or updates an existing one, setting the timestamps.
func (s *Store) SaveUser(u *User) error {
	now := Now()
	u.UpdatedAt = now
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
		return s.DB.Insert("users", u)
	}
	return s.DB.Update("users", u)
}

// DeleteUser removes the user with their pastes, folders, keys, notifications, comments and shares.
func (s *Store) DeleteUser(u *User) error {
	for _, p := range s.Pastes("WHERE `user_id` = ?", u.ID) {
		s.DeletePaste(p)
	}
	// DeleteFolder takes other people's pastes (filed here by an admin) out of the folder instead of leaving them
	// pointing at a folder that no longer exists; it also deletes subfolders
	for _, f := range s.RootFolders(u.ID) {
		s.DeleteFolder(f)
	}
	s.DB.Exec("DELETE FROM `pastefy_folder` WHERE `user_id` = ?", u.ID)
	s.DB.Exec("DELETE FROM `pastefy_auth_keys` WHERE `user_id` = ?", u.ID)
	s.DB.Exec("DELETE FROM `pastefy_notification` WHERE `user_id` = ?", u.ID)
	s.DB.Exec("DELETE FROM `pastefy_paste_comments` WHERE `user_id` = ?", u.ID)
	s.DB.Exec("DELETE FROM `pastefy_shared_pastes` WHERE `target_id` = ? OR `user_id` = ?", u.ID, u.ID)
	_, err := s.DB.Exec("DELETE FROM `pastefy_users` WHERE `id` = ?", u.ID)
	return err
}

// HasStarred reports whether the user starred the paste.
func (s *Store) HasStarred(u *User, p *Paste) bool {
	return s.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_stars` WHERE `paste` = ? AND `user_id` = ?", p.Key, u.ID) > 0
}

// Star adds a star (once) and raises the paste's engagement.
func (s *Store) Star(u *User, p *Paste) {
	if s.HasStarred(u, p) {
		return
	}
	s.DB.Insert("paste_stars", &PasteStar{Paste: Ptr(p.Key), UserID: Ptr(u.ID)})
	cp, cu := *p, *u
	s.Async(func() {
		if s.Search != nil {
			s.Search.AddStar(&cp, &cu)
		}
		s.AddInterest(&cp, 20)
	})
}

// Unstar removes the user's star and lowers the paste's engagement.
func (s *Store) Unstar(u *User, p *Paste) {
	s.DB.Exec("DELETE FROM `pastefy_paste_stars` WHERE `paste` = ? AND `user_id` = ?", p.Key, u.ID)
	cp, cu := *p, *u
	s.Async(func() {
		if s.Search != nil {
			s.Search.RemoveStar(&cp, &cu)
		}
		s.AddInterest(&cp, -20)
	})
}

// SendNotification stores a notification for the user.
func (s *Store) SendNotification(userID, message, url string) error {
	now := Now()
	return s.DB.Insert("notification", &Notification{
		Message: Ptr(message), UserID: Ptr(userID), URL: Ptr(url),
		AlreadyRead: Ptr(false), Received: Ptr(false), CreatedAt: now, UpdatedAt: now,
	})
}

// NewAuthKey returns an unsaved key of the given type with a random 60-character value.
func NewAuthKey(userID, keyType string) *AuthKey {
	return &AuthKey{Key: Ptr(RandomString(60)), UserID: Ptr(userID), Type: Ptr(keyType)}
}

// AuthKeyByKey returns the key row, or nil.
func (s *Store) AuthKeyByKey(key string) *AuthKey {
	var k AuthKey
	if err := s.DB.Get(&k, "SELECT * FROM `pastefy_auth_keys` WHERE `key` = ? LIMIT 1", key); err != nil {
		return nil
	}
	return &k
}

// SaveAuthKey inserts a new key (ID 0) or updates an existing one, setting the timestamps.
func (s *Store) SaveAuthKey(k *AuthKey) error {
	now := Now()
	k.UpdatedAt = now
	if k.ID == 0 {
		k.CreatedAt = now
		return s.DB.Insert("auth_keys", k)
	}
	return s.DB.Update("auth_keys", k)
}

// DeleteAuthKey removes a key.
func (s *Store) DeleteAuthKey(k *AuthKey) error {
	_, err := s.DB.Exec("DELETE FROM `pastefy_auth_keys` WHERE `id` = ?", k.ID)
	return err
}

// ScopeList returns the key's scopes.
func (k *AuthKey) ScopeList() []string {
	var out []string
	if k.Scopes != nil {
		_ = json.Unmarshal([]byte(*k.Scopes), &out)
	}
	return out
}

// AddScope adds a scope to the key.
func (k *AuthKey) AddScope(scope string) {
	list := append(k.ScopeList(), scope)
	b, _ := json.Marshal(list)
	k.Scopes = Ptr(string(b))
}

func (k *AuthKey) hasScope(scope string) bool {
	if Deref(k.Type) != AuthKeyAccessToken {
		return true
	}
	for _, s := range k.ScopeList() {
		if s == scope {
			return true
		}
	}
	return false
}

// HasPermission checks a permission such as "pastes:read" against the key's scopes. Keys that aren't access tokens
// have every permission.
func (k *AuthKey) HasPermission(permission string) bool {
	if permission == "" {
		return true
	}
	group, _, _ := strings.Cut(permission, ":")
	return k.hasScope(permission) || k.hasScope(group)
}

// HasAnyPermission is true when the key has at least one of the permissions.
func (k *AuthKey) HasAnyPermission(permissions ...string) bool {
	for _, p := range permissions {
		if k.HasPermission(p) {
			return true
		}
	}
	return false
}
