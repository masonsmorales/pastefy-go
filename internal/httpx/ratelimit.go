package httpx

import (
	"strconv"
	"sync"
	"time"
)

// RateLimiter allows limit requests per client address (see ClientIP) in each window, like the Java server's
// RequestRateLimiter. A client's window starts with its first request and lasts window; every request in it counts,
// refused ones included, and the window doesn't move while it lasts.
type RateLimiter struct {
	window time.Duration
	limit  int
	mu     sync.Mutex
	state  map[string]*bucket
}

type bucket struct {
	start time.Time
	count int
}

// NewRateLimiter returns a limiter (window at least 1 ms, limit at least 1) and starts removing ended windows every
// minute, or every window when that is longer.
func NewRateLimiter(window time.Duration, limit int) *RateLimiter {
	rl := &RateLimiter{window: max(window, time.Millisecond), limit: max(limit, 1), state: map[string]*bucket{}}
	go func() {
		t := time.NewTicker(max(time.Minute, rl.window))
		defer t.Stop()
		for range t.C {
			rl.purge(time.Now())
		}
	}()
	return rl
}

func (rl *RateLimiter) purge(now time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	for ip, b := range rl.state {
		if !b.start.Add(rl.window).After(now) {
			delete(rl.state, ip)
		}
	}
}

// Middleware counts the request, sets the X-Rate-Limit-* headers and refuses the request with 429 when the client is
// over the limit (the headers are on that answer too).
func (rl *RateLimiter) Middleware(c *Ctx) error {
	// The client's address: X-Forwarded-For counts only on connections from PASTEFY_TRUSTED_PROXIES, so a client
	// can't reset its limit by sending a new header on each request
	ip := ClientIP(c.R)
	now := time.Now()
	rl.mu.Lock()
	b, ok := rl.state[ip]
	if !ok || !b.start.Add(rl.window).After(now) {
		b = &bucket{start: now}
		rl.state[ip] = b
	}
	b.count++
	used, reset := b.count, b.start.Add(rl.window)
	rl.mu.Unlock()
	c.SetHeader("X-Rate-Limit-Limit", strconv.Itoa(rl.limit))
	c.SetHeader("X-Rate-Limit-Remaining", strconv.Itoa(max(0, rl.limit-used)))
	c.SetHeader("X-Rate-Limit-Reset", strconv.FormatInt(reset.UnixMilli()/1000, 10))
	if used > rl.limit {
		return RateLimited()
	}
	return nil
}
