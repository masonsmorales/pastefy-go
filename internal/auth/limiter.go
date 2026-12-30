package auth

import (
	"sync"
	"time"
)

// Limiter is an in-memory limiter for failed local sign-ins and similar attempts: it blocks a key (a client IP, a
// username or an email address) after maxFailures failures inside window.
type Limiter struct {
	maxFailures int
	window      time.Duration
	now         func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
}

// NewLimiter returns a limiter that blocks a key after maxFailures failures within window.
func NewLimiter(maxFailures int, window time.Duration) *Limiter {
	return &Limiter{maxFailures: maxFailures, window: window, now: time.Now, failures: map[string][]time.Time{}}
}

// IsBlocked reports whether the key has reached the failure limit.
func (l *Limiter) IsBlocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	d, ok := l.failures[key]
	if !ok {
		return false
	}
	d = l.prune(d)
	l.failures[key] = d
	return len(d) >= l.maxFailures
}

// RecordFailure counts one failure for the key.
func (l *Limiter) RecordFailure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.failures) > 100_000 { // memory guard
		l.failures = map[string][]time.Time{}
	}
	l.failures[key] = append(l.prune(l.failures[key]), l.now())
}

// Reset forgets the key's failures (after a successful sign-in).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}

// prune drops failures older than the window.
func (l *Limiter) prune(d []time.Time) []time.Time {
	cutoff := l.now().Add(-l.window)
	i := 0
	for i < len(d) && d[i].Before(cutoff) {
		i++
	}
	return d[i:]
}
