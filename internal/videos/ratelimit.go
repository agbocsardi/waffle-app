package videos

import (
	"sync"
	"time"
)

// RateLimiter enforces a per-user maximum number of uploads in a sliding window.
type RateLimiter struct {
	limit  int
	window time.Duration
	mu     sync.Mutex
	uses   map[string][]time.Time
}

// NewRateLimiter creates a rate limiter allowing at most limit uploads per window.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit < 1 {
		limit = 1
	}
	if window < 1 {
		window = time.Second
	}
	return &RateLimiter{
		limit:  limit,
		window: window,
		uses:   make(map[string][]time.Time),
	}
}

// Allow reports whether another upload is allowed for the user right now.
func (r *RateLimiter) Allow(user string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-r.window)

	recent := r.uses[user][:0]
	for _, t := range r.uses[user] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}

	if len(recent) >= r.limit {
		r.uses[user] = recent
		return false
	}

	r.uses[user] = append(recent, now)
	return true
}
