package delivery

import (
	"sync"
	"time"
)

const (
	DefaultRequestsPerWindow = 30
	DefaultRequestWindow     = time.Minute
	rateLimitBackoff         = time.Minute
	maxRateLimitBackoff      = time.Hour
	rateLimitReserve         = 100
)

type RequestBudget struct {
	limit  int
	window time.Duration

	mu      sync.Mutex
	start   time.Time
	used    int
	until   time.Time
	strikes int
}

func NewRequestBudget(limit int, window time.Duration) *RequestBudget {
	if limit <= 0 {
		limit = DefaultRequestsPerWindow
	}
	if window <= 0 {
		window = DefaultRequestWindow
	}
	return &RequestBudget{limit: limit, window: window}
}

func (b *RequestBudget) Take(now time.Time) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(b.until) {
		return false
	}
	if b.start.IsZero() || !now.Before(b.start.Add(b.window)) || now.Before(b.start) {
		b.start, b.used = now, 0
	}
	if b.used >= b.limit {
		return false
	}
	b.used++
	return true
}

func (b *RequestBudget) RateLimited(now time.Time) time.Time {
	if b == nil {
		return now
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delay := rateLimitBackoff
	for i := 0; i < b.strikes && delay < maxRateLimitBackoff; i++ {
		delay *= 2
	}
	b.strikes++
	b.pause(now.Add(min(delay, maxRateLimitBackoff)))
	return b.until
}

func (b *RequestBudget) Observe(remaining int, resetAt time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.strikes = 0
	if remaining < rateLimitReserve && !resetAt.IsZero() {
		b.pause(resetAt)
	}
}

func (b *RequestBudget) Succeeded() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.strikes = 0
}

func (b *RequestBudget) RetryAt() time.Time {
	if b == nil {
		return time.Time{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.until
}

func (b *RequestBudget) pause(until time.Time) {
	if until.After(b.until) {
		b.until = until
	}
}
