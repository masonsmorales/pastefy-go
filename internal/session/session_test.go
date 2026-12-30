package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// newStore opens a migrated SQLite database in a temporary directory. (The testapp helper can't be used here:
// it imports app, which imports this package.)
func newStore(t *testing.T) *store.Store {
	t.Helper()
	cfg := config.New()
	cfg.Set("database.driver", "sqlite")
	cfg.Set("database.file", filepath.Join(t.TempDir(), "session.sqlite"))
	db, err := store.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	return store.New(db)
}

// clock is a controllable time source for Policy.now.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

var start = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

// newPolicy returns the default policy on a fresh database with its clock at start.
func newPolicy(t *testing.T, settings map[string]string) (*Policy, *clock) {
	t.Helper()
	cfg := config.New()
	for k, v := range settings {
		cfg.Set(k, v)
	}
	p := FromConfig(cfg, newStore(t))
	c := &clock{t: start}
	p.now = c.now
	return p, c
}

// newSession starts and saves a browser session for a fresh user id.
func newSession(t *testing.T, p *Policy, remember bool) *store.AuthKey {
	t.Helper()
	k := p.Start(store.NewAuthKey("user0001", store.AuthKeyUser), remember)
	if err := p.store.SaveAuthKey(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// reload reads the key again from the database (nil when it was deleted).
func reload(p *Policy, k *store.AuthKey) *store.AuthKey { return p.store.AuthKeyByKey(*k.Key) }

func TestFromConfigDefaults(t *testing.T) {
	p := FromConfig(config.New(), nil)
	if p.Idle != 8*time.Hour {
		t.Errorf("Idle = %v, want 8h", p.Idle)
	}
	if p.MaxAge != 12*time.Hour {
		t.Errorf("MaxAge = %v, want 12h", p.MaxAge)
	}
	if p.Remember != 30*24*time.Hour {
		t.Errorf("Remember = %v, want 30 days", p.Remember)
	}
	if p.RememberDays() != 30 {
		t.Errorf("RememberDays = %d, want 30", p.RememberDays())
	}
	if p.now == nil {
		t.Error("now not set")
	}
}

func TestFromConfigSettings(t *testing.T) {
	cases := []struct {
		name                   string
		idle, maxAge, remember string
		wantIdle, wantMax      time.Duration
		wantRemember           time.Duration
	}{
		{"custom", "30", "2", "7", 30 * time.Minute, 2 * time.Hour, 7 * 24 * time.Hour},
		{"spaces", " 15 ", " 1 ", " 1 ", 15 * time.Minute, time.Hour, 24 * time.Hour},
		{"zero uses defaults", "0", "0", "0", 8 * time.Hour, 12 * time.Hour, 30 * 24 * time.Hour},
		{"negative uses defaults", "-5", "-1", "-30", 8 * time.Hour, 12 * time.Hour, 30 * 24 * time.Hour},
		{"not numbers use defaults", "abc", "1.5", "", 8 * time.Hour, 12 * time.Hour, 30 * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.New()
			cfg.Set("pastefy.session.idleminutes", tc.idle)
			cfg.Set("pastefy.session.maxhours", tc.maxAge)
			cfg.Set("pastefy.session.rememberdays", tc.remember)
			p := FromConfig(cfg, nil)
			if p.Idle != tc.wantIdle || p.MaxAge != tc.wantMax || p.Remember != tc.wantRemember {
				t.Errorf("got idle %v, max %v, remember %v; want %v, %v, %v",
					p.Idle, p.MaxAge, p.Remember, tc.wantIdle, tc.wantMax, tc.wantRemember)
			}
			if got, want := p.RememberDays(), int64(tc.wantRemember/(24*time.Hour)); got != want {
				t.Errorf("RememberDays = %d, want %d", got, want)
			}
		})
	}
}

func TestFromConfigEnvironmentVariables(t *testing.T) {
	cfg := config.Load("", []string{
		"PASTEFY_SESSION_IDLE_MINUTES=60",
		"PASTEFY_SESSION_MAX_HOURS=3",
		"PASTEFY_REMEMBER_ME_DAYS=14",
	}, nil)
	p := FromConfig(cfg, nil)
	if p.Idle != time.Hour || p.MaxAge != 3*time.Hour || p.Remember != 14*24*time.Hour {
		t.Errorf("got idle %v, max %v, remember %v", p.Idle, p.MaxAge, p.Remember)
	}
}

func TestStart(t *testing.T) {
	p, _ := newPolicy(t, nil)
	cases := []struct {
		name     string
		remember bool
		wantEnd  time.Duration
	}{
		{"remember me off by default lifetime", false, 12 * time.Hour},
		{"remember me", true, 30 * 24 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A key of another type becomes a browser session
			in := store.NewAuthKey("user0001", store.AuthKeyAPI)
			k := p.Start(in, tc.remember)
			if k != in {
				t.Error("Start must return the same key")
			}
			if store.Deref(k.Type) != store.AuthKeyUser {
				t.Errorf("type = %q, want USER", store.Deref(k.Type))
			}
			if k.Remember == nil || *k.Remember != tc.remember {
				t.Errorf("remember = %v, want %v", k.Remember, tc.remember)
			}
			if k.LastUsedAt == nil || !k.LastUsedAt.Equal(start) {
				t.Errorf("last used = %v, want %v", k.LastUsedAt, start)
			}
			if k.ExpiresAt == nil || !k.ExpiresAt.Equal(start.Add(tc.wantEnd)) {
				t.Errorf("expires = %v, want %v", k.ExpiresAt, start.Add(tc.wantEnd))
			}
		})
	}
}

func TestStartTruncatesToSeconds(t *testing.T) {
	p, c := newPolicy(t, nil)
	c.t = start.Add(1500 * time.Millisecond)
	k := p.Start(store.NewAuthKey("user0001", store.AuthKeyUser), false)
	if !k.LastUsedAt.Equal(start.Add(time.Second)) {
		t.Errorf("last used = %v, want whole seconds", k.LastUsedAt)
	}
}

func TestCheckLifetimes(t *testing.T) {
	type step struct {
		advance time.Duration
		want    bool
	}
	cases := []struct {
		name     string
		remember bool
		steps    []step
	}{
		{"fresh session works", false, []step{{0, true}}},
		{"idle exactly 8 hours still works", false, []step{{8 * time.Hour, true}}},
		{"idle 8 hours and a second ends it", false, []step{{8*time.Hour + time.Second, false}}},
		// 10 hours after sign-in but only 5 since the last use
		{"use resets the idle timer", false, []step{{5 * time.Hour, true}, {5 * time.Hour, true}}},
		{"idle limit counts from the last use", false, []step{{2 * time.Hour, true}, {8*time.Hour + time.Second, false}}},
		{"activity can't pass 12 hours", false, []step{
			{4 * time.Hour, true}, {4 * time.Hour, true}, {4 * time.Hour, true}, {time.Second, false},
		}},
		{"remember me ignores the idle timer", true, []step{{29 * 24 * time.Hour, true}}},
		{"remember me lasts exactly 30 days", true, []step{{30 * 24 * time.Hour, true}}},
		{"remember me ends after 30 days", true, []step{{30*24*time.Hour + time.Second, false}}},
		{"remember me ends after 30 days even with use", true, []step{
			{10 * 24 * time.Hour, true}, {10 * 24 * time.Hour, true}, {10 * 24 * time.Hour, true}, {time.Second, false},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, c := newPolicy(t, nil)
			k := newSession(t, p, tc.remember)
			for i, s := range tc.steps {
				c.advance(s.advance)
				// Each request loads the key again, as authenticate does
				cur := reload(p, k)
				if cur == nil {
					t.Fatalf("step %d: key gone before the check", i)
				}
				if got := p.Check(cur); got != s.want {
					t.Fatalf("step %d (+%v, %v after start): Check = %v, want %v", i, s.advance, c.t.Sub(start), got, s.want)
				}
				if !s.want {
					if reload(p, k) != nil {
						t.Fatalf("step %d: ended session was not deleted", i)
					}
					return
				}
			}
		})
	}
}

func TestCheckCustomLimits(t *testing.T) {
	p, c := newPolicy(t, map[string]string{
		"pastefy.session.idleminutes":  "10",
		"pastefy.session.maxhours":     "1",
		"pastefy.session.rememberdays": "2",
	})
	k := newSession(t, p, false)
	c.advance(10*time.Minute + time.Second)
	if p.Check(reload(p, k)) {
		t.Error("10-minute idle limit not applied")
	}

	k = newSession(t, p, true)
	c.advance(2*24*time.Hour + time.Second)
	if p.Check(reload(p, k)) {
		t.Error("2-day remember limit not applied")
	}
}

func TestCheckTouchesLastUsed(t *testing.T) {
	p, c := newPolicy(t, nil)
	k := newSession(t, p, false)

	// Within a minute of the last use nothing is written
	c.advance(30 * time.Second)
	cur := reload(p, k)
	if !p.Check(cur) {
		t.Fatal("refused")
	}
	if got := reload(p, k).LastUsedAt; !got.Equal(start) {
		t.Errorf("last used written too early: %v", got)
	}

	// After a minute it is updated, in memory and in the database
	c.advance(31 * time.Second)
	cur = reload(p, k)
	if !p.Check(cur) {
		t.Fatal("refused")
	}
	want := start.Add(61 * time.Second)
	if !cur.LastUsedAt.Equal(want) {
		t.Errorf("in-memory last used = %v, want %v", cur.LastUsedAt, want)
	}
	if got := reload(p, k).LastUsedAt; got == nil || !got.Equal(want) {
		t.Errorf("stored last used = %v, want %v", got, want)
	}
}

func TestCheckOtherKeyTypesUntouched(t *testing.T) {
	p, c := newPolicy(t, nil)
	past := start.Add(-time.Hour)
	for _, typ := range []string{store.AuthKeyAPI, store.AuthKeyAccessToken} {
		k := store.NewAuthKey("user0001", typ)
		k.ExpiresAt = &past
		k.LastUsedAt = &past
		if err := p.store.SaveAuthKey(k); err != nil {
			t.Fatal(err)
		}
		c.advance(365 * 24 * time.Hour)
		if !p.Check(reload(p, k)) {
			t.Errorf("%s key refused", typ)
		}
		if reload(p, k) == nil {
			t.Errorf("%s key deleted", typ)
		}
	}
}

func TestCheckLegacySessionWithoutEnd(t *testing.T) {
	p, c := newPolicy(t, nil)
	// A session from before 7.0.0: no remember, end or last use
	k := store.NewAuthKey("user0001", store.AuthKeyUser)
	if err := p.store.SaveAuthKey(k); err != nil {
		t.Fatal(err)
	}
	if !p.Check(reload(p, k)) {
		t.Fatal("legacy session refused")
	}
	stored := reload(p, k)
	if !store.Deref(stored.Remember) {
		t.Error("legacy session not marked remembered")
	}
	if stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(start.Add(30*24*time.Hour)) {
		t.Errorf("legacy session end = %v, want 30 days from now", stored.ExpiresAt)
	}
	if stored.LastUsedAt == nil || !stored.LastUsedAt.Equal(start) {
		t.Errorf("legacy session last used = %v", stored.LastUsedAt)
	}
	// From then on it ends like a remembered session
	c.advance(30*24*time.Hour + time.Second)
	if p.Check(reload(p, k)) {
		t.Error("legacy session outlived 30 days")
	}
}

func TestPurge(t *testing.T) {
	p, c := newPolicy(t, nil)
	save := func(typ string, remember *bool, expires, lastUsed *time.Time) *store.AuthKey {
		k := store.NewAuthKey("user0001", typ)
		k.Remember, k.ExpiresAt, k.LastUsedAt = remember, expires, lastUsed
		if err := p.store.SaveAuthKey(k); err != nil {
			t.Fatal(err)
		}
		return k
	}
	at := func(d time.Duration) *time.Time { v := start.Add(d); return &v }
	yes, no := store.Ptr(true), store.Ptr(false)

	cases := []struct {
		name string
		key  *store.AuthKey
		keep bool
	}{
		{"active session", save(store.AuthKeyUser, no, at(4*time.Hour), at(-time.Hour)), true},
		{"idle session past 8 hours", save(store.AuthKeyUser, no, at(4*time.Hour), at(-8*time.Hour-time.Minute)), false},
		{"session past its end", save(store.AuthKeyUser, no, at(-time.Minute), at(-2*time.Minute)), false},
		{"remembered session idle for days", save(store.AuthKeyUser, yes, at(20*24*time.Hour), at(-9*24*time.Hour)), true},
		{"remembered session past its end", save(store.AuthKeyUser, yes, at(-time.Second), at(-24*time.Hour)), false},
		{"legacy session without end", save(store.AuthKeyUser, nil, nil, nil), true},
		{"API key with old dates", save(store.AuthKeyAPI, no, at(-time.Hour), at(-48*time.Hour)), true},
		{"access token with old dates", save(store.AuthKeyAccessToken, no, at(-time.Hour), at(-48*time.Hour)), true},
	}
	// The stored values are compared with the clock, not the wall clock
	c.t = start
	p.Purge()
	for _, tc := range cases {
		if got := reload(p, tc.key) != nil; got != tc.keep {
			t.Errorf("%s: kept = %v, want %v", tc.name, got, tc.keep)
		}
	}
}
