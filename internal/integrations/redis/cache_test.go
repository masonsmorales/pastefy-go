package redis

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/integrations/testapp"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

func newCache(t *testing.T) (*Cache, *miniredis.Miniredis) {
	m := miniredis.RunT(t)
	c := NewWithClient(goredis.NewClient(&goredis.Options{Addr: m.Addr()}))
	return c, m
}

func TestKeysAndTTLMatchJava(t *testing.T) {
	c, m := newCache(t)
	p := &store.Paste{ID: 42}
	c.IncreaseAccessCount(p)
	if v, _ := m.Get("paste:42:accessCount"); v != "1" {
		t.Fatalf("count = %q", v)
	}
	if ttl := m.TTL("paste:42:accessCount"); ttl != 30*time.Minute {
		t.Errorf("ttl = %v", ttl)
	}
	c.IncreaseAccessCount(p)
	c.IncreaseAccessCount(p)
	if n := c.AccessCount(p); n != 3 {
		t.Errorf("count = %d", n)
	}
	// INCR keeps the lifetime of the first read
	m.FastForward(10 * time.Minute)
	c.IncreaseAccessCount(p)
	if ttl := m.TTL("paste:42:accessCount"); ttl != 20*time.Minute {
		t.Errorf("ttl after incr = %v", ttl)
	}

	if _, ok := c.Content(p); ok {
		t.Error("unexpected cached content")
	}
	c.SetContent(p, "hello")
	if v, _ := m.Get("paste:42"); v != "hello" {
		t.Errorf("content = %q", v)
	}
	if ttl := m.TTL("paste:42"); ttl != 30*time.Minute {
		t.Errorf("content ttl = %v", ttl)
	}
	if s, ok := c.Content(p); !ok || s != "hello" {
		t.Errorf("got %q %v", s, ok)
	}
	c.Delete(p)
	if m.Exists("paste:42") {
		t.Error("not deleted")
	}
	m.FastForward(31 * time.Minute)
	if n := c.AccessCount(p); n != 0 {
		t.Errorf("count after expiry = %d", n)
	}
}

func TestUnreachableRedisDoesNotBreakReads(t *testing.T) {
	c := NewWithClient(goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1}))
	p := &store.Paste{ID: 1}
	c.IncreaseAccessCount(p)
	if c.AccessCount(p) != 0 {
		t.Error("expected 0")
	}
	if _, ok := c.Content(p); ok {
		t.Error("expected no content")
	}
}

// A paste read more than ten times is served from Redis, and saving it drops the cached copy.
func TestStoreUsesCacheAfterTenReads(t *testing.T) {
	c, m := newCache(t)
	a := testapp.New(t, nil)
	a.Store.Cache = c
	p := testapp.Paste(t, a, "cacheKey", "t", "original", nil)
	for i := 0; i < 11; i++ {
		if got := a.Store.Content(p, true); got != "original" {
			t.Fatalf("read %d: %q", i, got)
		}
	}
	if v, _ := m.Get("paste:1"); v != "original" {
		t.Fatalf("not cached after 11 reads: %q", v)
	}
	// Below the threshold a cached copy is served as it is (above it, it is refreshed from the database first)
	m.Set("paste:1:accessCount", "1")
	m.Set("paste:1", "from cache")
	if got := a.Store.Content(p, true); got != "from cache" {
		t.Errorf("got %q", got)
	}
	p.SetContent("changed")
	if err := a.Store.SavePaste(p); err != nil {
		t.Fatal(err)
	}
	if m.Exists("paste:1") {
		t.Error("cache not cleared on save")
	}
}

func TestOptionsFromSettings(t *testing.T) {
	cfg := config.New()
	cfg.Set("redis.host", "cache")
	cfg.Set("redis.port", "6380")
	cfg.Set("redis.pool.max", "10")
	cfg.Set("redis.pool.maxidle", "5")
	cfg.Set("redis.pool.minidle", "2")
	cfg.Set("redis.pool.timeout", "250")
	o := Options(cfg)
	if o.Addr != "cache:6380" || o.PoolSize != 10 || o.MaxIdleConns != 5 || o.MinIdleConns != 2 ||
		o.DialTimeout != 250*time.Millisecond || o.ConnMaxIdleTime != time.Minute {
		t.Errorf("got %+v", o)
	}
	if New(config.New()) != nil {
		t.Error("expected nil without REDIS_HOST")
	}
}
