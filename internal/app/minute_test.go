package app

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// newTestApp builds an App on a migrated SQLite file (internal tests can't use testapp, which imports this package).
func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := config.New()
	cfg.Set("database.driver", "sqlite")
	cfg.Set("database.file", filepath.Join(dir, "test.sqlite"))
	cfg.Set("pastefy.upload.dir", filepath.Join(dir, "uploads"))
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.DB.Close() })
	if err := a.Migrate(true); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestMinuteLoopRunsHousekeepingAndTasks(t *testing.T) {
	var logBuf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	a := newTestApp(t)
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)
	for key, expire := range map[string]*time.Time{"expired1": &past, "future01": &future, "forever1": nil} {
		p := store.NewPaste()
		p.Key = key
		p.ExpireAt = expire
		now := store.Now()
		p.CreatedAt, p.UpdatedAt = &now, &now
		if err := a.DB.Insert("pastes", p); err != nil {
			t.Fatal(err)
		}
	}
	ended := store.NewAuthKey("user0001", store.AuthKeyUser)
	ended.Remember = store.Ptr(true)
	ended.ExpiresAt = &past
	if err := a.Store.SaveAuthKey(ended); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(a.Files.Root(), "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	stale, fresh := filepath.Join(tmp, "stale"), filepath.Join(tmp, "fresh")
	for _, f := range []string{stale, fresh} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	var order []string
	a.EveryMinute(func() { order = append(order, "first") })
	a.EveryMinute(func() { order = append(order, "second") })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// With the context already ended the loop runs once and returns
	a.minuteLoop(ctx)

	if strings.Join(order, ",") != "first,second" {
		t.Errorf("tasks ran %v", order)
	}
	if a.Store.PasteByKey("expired1") != nil {
		t.Error("expired paste wasn't deleted")
	}
	if a.Store.PasteByKey("future01") == nil || a.Store.PasteByKey("forever1") == nil {
		t.Error("a paste that hasn't expired was deleted")
	}
	if a.Store.AuthKeyByKey(*ended.Key) != nil {
		t.Error("ended session wasn't purged")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("stale partial upload wasn't removed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("recent partial upload was removed")
	}
}

func TestMinuteLoopRecoversFromAPanic(t *testing.T) {
	var logBuf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	a := newTestApp(t)
	ran := false
	a.EveryMinute(func() { panic("task exploded") })
	a.EveryMinute(func() { ran = true })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.minuteLoop(ctx) // must not panic
	if !strings.Contains(logBuf.String(), "minutely task failed: task exploded") {
		t.Errorf("log %q", logBuf.String())
	}
	// A panic ends that minute's run, so the tasks after it wait for the next minute
	if ran {
		t.Error("task after the panicking one ran in the same minute")
	}
}

func TestMinuteLoopStopsWhenContextEnds(t *testing.T) {
	a := newTestApp(t)
	started := make(chan struct{})
	a.EveryMinute(func() { close(started) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.minuteLoop(ctx); close(done) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first run didn't start at once")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop didn't stop when its context ended")
	}
}
