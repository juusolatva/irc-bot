package irc

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(3, 2*time.Second)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if d := l.reserve(); d != 0 {
			t.Fatalf("burst line %d delayed by %v", i, d)
		}
	}
	if d := l.reserve(); d != 2*time.Second {
		t.Fatalf("4th line delay = %v, want 2s", d)
	}
	if d := l.reserve(); d != 4*time.Second {
		t.Fatalf("5th line delay = %v, want 4s", d)
	}

	// After a long idle period the bucket is full again, but not more.
	now = now.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if d := l.reserve(); d != 0 {
			t.Fatalf("after idle, line %d delayed by %v", i, d)
		}
	}
	if l.reserve() == 0 {
		t.Fatal("bucket exceeded burst after idle")
	}
}

func TestLimiterDisabled(t *testing.T) {
	l := NewLimiter(1, 0)
	for i := 0; i < 10; i++ {
		if d := l.reserve(); d != 0 {
			t.Fatalf("disabled limiter delayed by %v", d)
		}
	}
}

func TestLimiterWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // fake clock
		l := NewLimiter(0, time.Hour) // a burst below one is raised to one
		start := time.Now()
		for i, want := range []time.Duration{0, time.Hour, 2 * time.Hour} {
			if err := l.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d != want {
				t.Errorf("line %d sent after %v, want %v", i, d, want)
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := l.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Wait = %v, want context.Canceled", err)
		}
	})
}
