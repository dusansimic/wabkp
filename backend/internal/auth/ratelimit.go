package auth

import (
	"sync"
	"time"
)

// LimiterMaxFailures and LimiterWindow set the login rate limit:
// 5 failed tries per client IP in 10 minutes.
const (
	LimiterMaxFailures = 5
	LimiterWindow      = 10 * time.Minute
)

// Limiter counts failed logins per key (client IP) in a sliding window.
// It lives in memory, so a restart resets it.
type Limiter struct {
	max    int
	window time.Duration
	now    func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
}

// NewLimiter returns a limiter. A nil now uses time.Now.
func NewLimiter(maxFailures int, window time.Duration, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{max: maxFailures, window: window, now: now, failures: map[string][]time.Time{}}
}

// Allowed reports whether the key may try to log in now.
func (l *Limiter) Allowed(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key)) < l.max
}

// Fail records one failed try.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	l.failures[key] = append(l.recent(key), l.now())
}

// Reset forgets the failures of a key, for example after a good login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}

// recent returns the failures of key inside the window. The caller holds mu.
func (l *Limiter) recent(key string) []time.Time {
	cutoff := l.now().Add(-l.window)
	ts := l.failures[key]
	i := 0
	for i < len(ts) && !ts[i].After(cutoff) {
		i++
	}
	if i > 0 {
		ts = ts[i:]
		if len(ts) == 0 {
			delete(l.failures, key)
		} else {
			l.failures[key] = ts
		}
	}
	return ts
}

// prune drops keys with no recent failures, so the map cannot grow without
// bound. The caller holds mu.
func (l *Limiter) prune() {
	for key := range l.failures {
		l.recent(key)
	}
}
