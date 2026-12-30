package httpx

import (
	"strconv"
	"sync"
	"time"
)

// RateLimiter allows limit requests per client address in each window, like the Java server's RateLimitMiddleware
// (the address is X-Forwarded-For when present, otherwise the connection's address).
type RateLimiter struct {
	window time.Duration
	limit  int
	mu     sync.Mutex
	state  map[string]*bucket
}

type bucket struct {
	reset time.Time
	left  int
}

// NewRateLimiter returns a limiter and starts its cleanup every 10 minutes.
func NewRateLimiter(window time.Duration, limit int) *RateLimiter {
	rl := &RateLimiter{window: window, limit: limit, state: map[string]*bucket{}}
	go func() {
		for range time.Tick(10 * time.Minute) {
			rl.mu.Lock()
			now := time.Now()
			for ip, b := range rl.state {
				if now.After(b.reset) {
					delete(rl.state, ip)
				}
			}
			rl.mu.Unlock()
		}
	}()
	return rl
}

// Middleware counts the request and refuses it with 429 when the client is over the limit.
func (rl *RateLimiter) Middleware(c *Ctx) error {
	ip := RemoteIP(c.R)
	if xff := c.Header("X-Forwarded-For"); xff != "" {
		ip = xff
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	b, ok := rl.state[ip]
	if ok && now.Before(b.reset) {
		if b.left <= 1 {
			return RateLimited()
		}
		b.left--
	} else {
		b = &bucket{reset: now.Add(rl.window), left: rl.limit}
		rl.state[ip] = b
	}
	c.SetHeader("X-Rate-Limit-Limit", strconv.Itoa(rl.limit))
	c.SetHeader("X-Rate-Limit-Remaining", strconv.Itoa(b.left))
	c.SetHeader("X-Rate-Limit-Reset", strconv.FormatInt(b.reset.Unix(), 10))
	return nil
}
