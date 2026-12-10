package irc

import (
	"context"
	"sync"
	"time"
)

// Limiter is a token bucket used to pace outgoing lines so the server does
// not disconnect the bot for flooding.
type Limiter struct {
	mu       sync.Mutex
	burst    float64
	interval time.Duration
	tokens   float64
	last     time.Time
	now      func() time.Time
}

// NewLimiter allows burst lines immediately and then one line per interval.
func NewLimiter(burst int, interval time.Duration) *Limiter {
	if burst < 1 {
		burst = 1
	}
	return &Limiter{
		burst:    float64(burst),
		interval: interval,
		tokens:   float64(burst),
		now:      time.Now,
	}
}

// reserve takes one token and returns how long the caller must wait before
// sending.
func (l *Limiter) reserve() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if l.interval <= 0 {
		return 0
	}
	if !l.last.IsZero() {
		l.tokens += float64(now.Sub(l.last)) / float64(l.interval)
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
	}
	l.last = now
	l.tokens--
	if l.tokens >= 0 {
		return 0
	}
	return time.Duration(-l.tokens * float64(l.interval))
}

// Wait blocks until one line may be sent or the context is cancelled.
func (l *Limiter) Wait(ctx context.Context) error {
	d := l.reserve()
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
