package store

import (
	"testing"
	"time"
)

func TestUsersCRUD(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		u := s.NewUser()
		if len(u.ID) != 8 || u.UserType() != UserTypeUser || !u.CreatedAt.IsZero() {
			t.Fatalf("NewUser = %+v", u)
		}
		u.Name = Ptr("Ada")
		u.UniqueName = Ptr("ada")
		u.AuthProvider = Ptr("LOCAL")
		u.PasswordHash = Ptr("$argon2id$hash")
		u.TimeZone = Ptr("America/Los_Angeles")
		if err := s.SaveUser(u); err != nil {
			t.Fatal(err)
		}
		if u.CreatedAt.IsZero() || !u.CreatedAt.Equal(u.UpdatedAt) {
			t.Errorf("timestamps after insert: %v %v", u.CreatedAt, u.UpdatedAt)
		}
		created := u.CreatedAt

		got := s.UserByID(u.ID)
		if got == nil || Deref(got.Name) != "Ada" || !got.IsLocal() || Deref(got.PasswordHash) != "$argon2id$hash" ||
			Deref(got.TimeZone) != "America/Los_Angeles" || !got.CreatedAt.Equal(created) {
			t.Fatalf("UserByID = %+v", got)
		}
		if byName := s.UserByName("ada"); byName == nil || byName.ID != u.ID {
			t.Errorf("UserByName = %+v", byName)
		}
		if s.UserByID("") != nil || s.UserByID("nobody00") != nil || s.UserByName("nobody") != nil {
			t.Error("lookup of a missing user returned a user")
		}

		// Update keeps created_at and writes every column
		got.Type = Ptr(UserTypeBlocked)
		got.TimeZone = nil
		got.UpdatedAt = created.Add(-time.Hour)
		if err := s.SaveUser(got); err != nil {
			t.Fatal(err)
		}
		again := s.UserByID(u.ID)
		if again.RoleCheck() || again.UserType() != UserTypeBlocked || again.TimeZone != nil || !again.CreatedAt.Equal(created) || again.UpdatedAt.Before(created) {
			t.Errorf("after update %+v", again)
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_users`"); n != 1 {
			t.Errorf("%d users, want 1", n)
		}

		admin := saveUser(t, s, UserTypeAdmin)
		saveUser(t, s, UserTypeAwaitingAccess)
		if admins := s.Users("WHERE `type` = ?", UserTypeAdmin); len(admins) != 1 || admins[0].ID != admin.ID || !admins[0].IsAdmin() {
			t.Errorf("admins = %v", admins)
		}
		if all := s.Users("ORDER BY `id`"); len(all) != 3 {
			t.Errorf("Users = %d rows", len(all))
		}
		if bad := s.Users("WHERE ("); bad != nil {
			t.Errorf("invalid query returned %v", bad)
		}
	})
}

func TestNewUserAvoidsUsedIDs(t *testing.T) {
	s := newSQLiteStore(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		u := s.NewUser()
		if seen[u.ID] {
			t.Fatalf("NewUser returned the used id %s", u.ID)
		}
		seen[u.ID] = true
		must(t, s.SaveUser(u))
	}
}

func TestDeleteUser(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		victim, other := saveUser(t, s, UserTypeUser), saveUser(t, s, UserTypeUser)
		now := Now()
		for _, u := range []*User{victim, other} {
			p := savePaste(t, s, func(p *Paste) { p.UserID = Ptr(u.ID); p.Visibility = Ptr(VisibilityPrivate) })
			s.AddTag(p, "mine")
			f := NewFolder()
			f.UserID = Ptr(u.ID)
			must(t, s.SaveFolder(f))
			k := NewAuthKey(u.ID, AuthKeyUser)
			must(t, s.SaveAuthKey(k))
			must(t, s.SendNotification(u.ID, "hi", "/x"))
			must(t, s.DB.Insert("paste_comments", &PasteComment{UserID: Ptr(u.ID), Paste: Ptr("zzzzzzzz"), CreatedAt: now, UpdatedAt: now}))
		}
		// Shares in both directions
		must(t, s.DB.Insert("shared_pastes", &SharedPaste{UserID: Ptr(victim.ID), TargetID: Ptr(other.ID), Paste: Ptr("a"), CreatedAt: now, UpdatedAt: now}))
		must(t, s.DB.Insert("shared_pastes", &SharedPaste{UserID: Ptr(other.ID), TargetID: Ptr(victim.ID), Paste: Ptr("b"), CreatedAt: now, UpdatedAt: now}))
		must(t, s.DB.Insert("shared_pastes", &SharedPaste{UserID: Ptr(other.ID), TargetID: Ptr("third000"), Paste: Ptr("c"), CreatedAt: now, UpdatedAt: now}))

		if err := s.DeleteUser(victim); err != nil {
			t.Fatal(err)
		}
		if s.UserByID(victim.ID) != nil {
			t.Error("user still there")
		}
		for _, table := range []string{"pastes", "folder", "auth_keys", "notification", "paste_comments"} {
			if n := s.DB.Count("SELECT COUNT(*) FROM "+T(table)+" WHERE `user_id` = ?", victim.ID); n != 0 {
				t.Errorf("%d %s rows of the deleted user left", n, table)
			}
			if n := s.DB.Count("SELECT COUNT(*) FROM "+T(table)+" WHERE `user_id` = ?", other.ID); n != 1 {
				t.Errorf("%d %s rows of the other user, want 1", n, table)
			}
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_shared_pastes`"); n != 1 {
			t.Errorf("%d shares left, want only the one not involving the deleted user", n)
		}
		if n := s.DB.Count("SELECT COUNT(*) FROM `pastefy_paste_tags`"); n != 1 {
			t.Errorf("%d paste tags left, want 1", n)
		}
	})
}

func TestNotifications(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		must(t, s.SendNotification("user0001", "Your paste was starred", "/abc"))
		var n Notification
		must(t, s.DB.Get(&n, "SELECT * FROM `pastefy_notification` WHERE `user_id` = ?", "user0001"))
		if Deref(n.Message) != "Your paste was starred" || Deref(n.URL) != "/abc" || n.AlreadyRead == nil || *n.AlreadyRead ||
			n.Received == nil || *n.Received || n.CreatedAt.IsZero() || n.ID == 0 {
			t.Errorf("notification = %+v", n)
		}
	})
}

func TestAuthKeysCRUD(t *testing.T) {
	forEachBackend(t, func(t *testing.T, s *Store) {
		k := NewAuthKey("user0001", AuthKeyAccessToken)
		k.AddScope("pastes:read")
		k.Remember = Ptr(true)
		exp := Now().Add(12 * time.Hour)
		k.ExpiresAt = &exp
		if err := s.SaveAuthKey(k); err != nil {
			t.Fatal(err)
		}
		if k.ID == 0 || k.CreatedAt.IsZero() {
			t.Fatalf("after insert %+v", k)
		}
		got := s.AuthKeyByKey(*k.Key)
		if got == nil || got.ID != k.ID || !Deref(got.Remember) || got.ExpiresAt == nil || !got.ExpiresAt.Equal(exp) || got.LastUsedAt != nil {
			t.Fatalf("AuthKeyByKey = %+v", got)
		}
		// Scopes survive the database: the stored token still has exactly its permissions
		if !got.HasPermission("pastes:read") || got.HasPermission("pastes:write") || got.HasPermission("user:read") {
			t.Errorf("permissions of the stored token: scopes %v", got.ScopeList())
		}
		created := got.CreatedAt
		used := Now()
		got.LastUsedAt = &used
		if err := s.SaveAuthKey(got); err != nil {
			t.Fatal(err)
		}
		again := s.AuthKeyByKey(*k.Key)
		if again.LastUsedAt == nil || !again.LastUsedAt.Equal(used) || !again.CreatedAt.Equal(created) {
			t.Errorf("after update %+v", again)
		}
		if s.AuthKeyByKey("") != nil || s.AuthKeyByKey("nope") != nil {
			t.Error("lookup of a missing key returned a key")
		}
		if err := s.DeleteAuthKey(again); err != nil {
			t.Fatal(err)
		}
		if s.AuthKeyByKey(*k.Key) != nil {
			t.Error("key still there after DeleteAuthKey")
		}
	})
}
