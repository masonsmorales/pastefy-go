// Package session sets and checks the lifetimes of browser sessions (auth keys of type USER). API keys and
// third-party access tokens are not affected.
//
// Without "Remember me" the browser keeps the key only until it closes, and the server ends the session after
// PASTEFY_SESSION_IDLE_MINUTES without a request (default 480, 8 hours) or PASTEFY_SESSION_MAX_HOURS after sign-in
// (default 12), whichever comes first. With "Remember me" the browser keeps the key across restarts and the server
// ends the session PASTEFY_REMEMBER_ME_DAYS after sign-in (default 30). Signing out, a password reset and a
// password change end sessions on the server at once.
package session

import (
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

const touchInterval = time.Minute

// Policy holds the session lifetimes.
type Policy struct {
	Idle     time.Duration
	MaxAge   time.Duration
	Remember time.Duration
	store    *store.Store
	now      func() time.Time
}

// FromConfig reads the lifetimes from the settings.
func FromConfig(cfg *config.Config, s *store.Store) *Policy {
	positive := func(key string, def int) int {
		v := cfg.Int(key, def)
		if v <= 0 {
			return def
		}
		return v
	}
	return &Policy{
		Idle:     time.Duration(positive("pastefy.session.idleminutes", 480)) * time.Minute,
		MaxAge:   time.Duration(positive("pastefy.session.maxhours", 12)) * time.Hour,
		Remember: time.Duration(positive("pastefy.session.rememberdays", 30)) * 24 * time.Hour,
		store:    s,
		now:      time.Now,
	}
}

// RememberDays is how long "Remember me" keeps someone signed in, in days.
func (p *Policy) RememberDays() int64 { return int64(p.Remember / (24 * time.Hour)) }

// Start sets the lifetime of a new browser session (the key isn't saved).
func (p *Policy) Start(k *store.AuthKey, rememberMe bool) *store.AuthKey {
	now := p.now().Truncate(time.Second)
	k.Type = store.Ptr(store.AuthKeyUser)
	k.Remember = store.Ptr(rememberMe)
	k.LastUsedAt = &now
	end := now.Add(p.MaxAge)
	if rememberMe {
		end = now.Add(p.Remember)
	}
	k.ExpiresAt = &end
	return k
}

// Check checks a key on use. It returns false, and deletes the key, when the browser session has ended.
func (p *Policy) Check(k *store.AuthKey) bool {
	if store.Deref(k.Type) != store.AuthKeyUser {
		return true
	}
	now := p.now().Truncate(time.Second)
	db := p.store.DB
	if k.ExpiresAt == nil {
		// Sessions from before 7.0.0 had no end. Treat them as remembered from now on.
		end := now.Add(p.Remember)
		k.Remember, k.ExpiresAt, k.LastUsedAt = store.Ptr(true), &end, &now
		db.Exec("UPDATE `pastefy_auth_keys` SET `remember` = ?, `expires_at` = ?, `last_used_at` = ? WHERE `id` = ?", true, end, now, k.ID)
		return true
	}
	if now.After(*k.ExpiresAt) {
		p.store.DeleteAuthKey(k)
		return false
	}
	if !store.Deref(k.Remember) && k.LastUsedAt != nil && now.After(k.LastUsedAt.Add(p.Idle)) {
		p.store.DeleteAuthKey(k)
		return false
	}
	if k.LastUsedAt == nil || now.After(k.LastUsedAt.Add(touchInterval)) {
		k.LastUsedAt = &now
		db.Exec("UPDATE `pastefy_auth_keys` SET `last_used_at` = ? WHERE `id` = ?", now, k.ID)
	}
	return true
}

// Purge deletes browser sessions that have ended.
func (p *Policy) Purge() {
	now := p.now()
	db := p.store.DB
	db.Exec("DELETE FROM `pastefy_auth_keys` WHERE `type` = ? AND `expires_at` IS NOT NULL AND `expires_at` < ?", store.AuthKeyUser, now)
	db.Exec("DELETE FROM `pastefy_auth_keys` WHERE `type` = ? AND `remember` = ? AND `last_used_at` < ?", store.AuthKeyUser, false, now.Add(-p.Idle))
}
