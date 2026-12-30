// Package testapp builds an App on a fresh SQLite database for the integration tests.
package testapp

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// New returns an App with migrated tables in a temporary SQLite file. settings are extra config keys.
func New(t testing.TB, settings map[string]string) *app.App {
	t.Helper()
	cfg := config.New()
	cfg.Set("database.driver", "sqlite")
	cfg.Set("database.file", filepath.Join(t.TempDir(), "test.sqlite"))
	cfg.Set("server.name", "http://localhost:1234")
	for k, v := range settings {
		cfg.Set(k, v)
	}
	a, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.DB.Close() })
	if err := a.Migrate(true); err != nil {
		t.Fatal(err)
	}
	return a
}

// User inserts a local user.
func User(t testing.TB, a *app.App, id, name string) *store.User {
	t.Helper()
	ts := time.Date(2026, 12, 30, 0, 21, 9, 0, time.UTC)
	u := &store.User{ID: id, Name: store.Ptr(name), UniqueName: store.Ptr(name), Email: store.Ptr(name + "@example.com"),
		AuthID: store.Ptr(name), AuthProvider: store.Ptr("LOCAL"), Type: store.Ptr(store.UserTypeUser), CreatedAt: ts, UpdatedAt: ts}
	if err := a.DB.Insert("users", u); err != nil {
		t.Fatal(err)
	}
	return u
}

// Paste inserts a public paste directly (without the side effects of SavePaste).
func Paste(t testing.TB, a *app.App, key, title, content string, owner *store.User) *store.Paste {
	t.Helper()
	p := store.NewPaste()
	p.Key = key
	p.Title = store.Ptr(title)
	p.SetContent(content)
	p.Version = store.Ptr(1)
	ts := time.Date(2026, 12, 30, 0, 21, 9, 0, time.UTC)
	p.CreatedAt, p.UpdatedAt = &ts, &ts
	if owner != nil {
		p.UserID = store.Ptr(owner.ID)
	}
	if err := a.DB.Insert("pastes", p); err != nil {
		t.Fatal(err)
	}
	return p
}
