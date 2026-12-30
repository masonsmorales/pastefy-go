// Package redis counts paste reads and caches the contents of often-read pastes in Redis when REDIS_HOST is set.
// It is a port of the Java server's PasteAccessCache and PasteContentCache: the keys (paste:<id> and
// paste:<id>:accessCount) and the 30-minute lifetime are the same, so both servers can share one Redis.
package redis

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// TTL is how long a read count and a cached content live.
const TTL = 30 * time.Minute

// Cache is the Redis-backed store.ContentCache.
type Cache struct {
	rdb *goredis.Client
	dev bool
}

// Options maps the REDIS_* settings to go-redis options. The Java pool settings map like this: REDIS_POOL_MAX is the
// pool size, REDIS_POOL_MAX_IDLE and REDIS_POOL_MIN_IDLE the idle connection limits, REDIS_POOL_TIMEOUT the dial,
// read and write timeout, and REDIS_POOL_MIN_EVICTABLE_IDLE_TIME_MILLIS how long an idle connection is kept. The test
// options have no counterpart: go-redis checks a pooled connection's health before reusing it.
func Options(cfg *config.Config) *goredis.Options {
	timeout := time.Duration(cfg.Int("redis.pool.timeout", 1000)) * time.Millisecond
	idle := time.Duration(cfg.Int("redis.pool.minevictableIdletimemillis", 60000)) * time.Millisecond
	if idle <= 0 {
		idle = -1 // never close idle connections, as a negative Java value meant
	}
	return &goredis.Options{
		Addr:            cfg.Get("redis.host", "") + ":" + strconv.Itoa(cfg.Int("redis.port", 6379)),
		PoolSize:        cfg.Int("redis.pool.max", 128),
		MaxIdleConns:    cfg.Int("redis.pool.maxidle", 64),
		MinIdleConns:    cfg.Int("redis.pool.minidle", 16),
		ConnMaxIdleTime: idle,
		DialTimeout:     timeout,
		ReadTimeout:     timeout,
		WriteTimeout:    timeout,
		PoolTimeout:     timeout + time.Second,
	}
}

// New connects with the REDIS_* settings. It returns nil when REDIS_HOST isn't set.
func New(cfg *config.Config) *Cache {
	if !cfg.Has("redis.host") {
		return nil
	}
	return &Cache{rdb: goredis.NewClient(Options(cfg)), dev: cfg.Bool("pastefy.dev", false)}
}

// NewWithClient wraps an existing client (tests).
func NewWithClient(rdb *goredis.Client) *Cache { return &Cache{rdb: rdb} }

func countKey(p *store.Paste) string   { return "paste:" + strconv.Itoa(p.ID) + ":accessCount" }
func contentKey(p *store.Paste) string { return "paste:" + strconv.Itoa(p.ID) }

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// IncreaseAccessCount counts a read; the first read of a period starts the 30-minute window.
func (c *Cache) IncreaseAccessCount(p *store.Paste) {
	cx, cancel := ctx()
	defer cancel()
	key := countKey(p)
	err := c.rdb.Get(cx, key).Err()
	switch {
	case err == nil:
		err = c.rdb.Incr(cx, key).Err()
	case errors.Is(err, goredis.Nil):
		err = c.rdb.SetEx(cx, key, "1", TTL).Err()
	}
	if err != nil {
		log.Printf("Failed to set access count for paste %d", p.ID)
		if c.dev {
			log.Printf("redis: %v", err)
		}
	}
}

// AccessCount returns the reads counted in the current window (0 when unknown).
func (c *Cache) AccessCount(p *store.Paste) int64 {
	cx, cancel := ctx()
	defer cancel()
	n, err := c.rdb.Get(cx, countKey(p)).Int64()
	if err != nil {
		if c.dev && !errors.Is(err, goredis.Nil) {
			log.Printf("redis: %v", err)
		}
		return 0
	}
	return n
}

// SetContent caches the content for 30 minutes.
func (c *Cache) SetContent(p *store.Paste, content string) {
	cx, cancel := ctx()
	defer cancel()
	if err := c.rdb.SetEx(cx, contentKey(p), content, TTL).Err(); err != nil {
		log.Printf("Failed to set cached content for paste %d", p.ID)
		if c.dev {
			log.Printf("redis: %v", err)
		}
	}
}

// Content returns the cached content, if any.
func (c *Cache) Content(p *store.Paste) (string, bool) {
	cx, cancel := ctx()
	defer cancel()
	s, err := c.rdb.Get(cx, contentKey(p)).Result()
	if err != nil {
		if !errors.Is(err, goredis.Nil) {
			log.Printf("Failed to get cached content for paste %d", p.ID)
			if c.dev {
				log.Printf("redis: %v", err)
			}
		}
		return "", false
	}
	return s, true
}

// Delete drops the cached content (after an edit or a delete).
func (c *Cache) Delete(p *store.Paste) {
	cx, cancel := ctx()
	defer cancel()
	if err := c.rdb.Del(cx, contentKey(p)).Err(); err != nil {
		log.Printf("Failed to delete cached content for paste %d: %v", p.ID, err)
	}
}
