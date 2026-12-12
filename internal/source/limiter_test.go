// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeClock only moves when something sleeps.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

func TestLimiterNeverExceedsRate(t *testing.T) {
	clk := newFakeClock()
	const interval = 3 * time.Second
	l := NewLimiter(clk, interval)
	ctx := context.Background()

	var mu sync.Mutex
	var starts []time.Time
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Wait(ctx); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			starts = append(starts, clk.Now())
			mu.Unlock()
		}()
	}
	wg.Wait()

	// The fake clock is shared and jumps forward, so check the reserved slots
	// instead of observed wall times: 20 requests need 19 intervals.
	if got, want := clk.Now().Sub(time.Unix(1_700_000_000, 0)), 19*interval; got < want {
		t.Fatalf("20 requests finished after %v, want at least %v", got, want)
	}
	if len(starts) != 20 {
		t.Fatalf("got %d starts", len(starts))
	}
}

func TestLimiterSequentialSpacing(t *testing.T) {
	clk := newFakeClock()
	l := NewLimiter(clk, 3*time.Second)
	ctx := context.Background()
	var prev time.Time
	for i := range 5 {
		if err := l.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		now := clk.Now()
		if i > 0 && now.Sub(prev) < 3*time.Second {
			t.Fatalf("request %d only %v after the previous one", i, now.Sub(prev))
		}
		prev = now
	}
}

func TestLimiterIdleDoesNotBank(t *testing.T) {
	clk := newFakeClock()
	l := NewLimiter(clk, 3*time.Second)
	ctx := context.Background()
	if err := l.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	_ = clk.Sleep(ctx, time.Minute) // idle for a long time
	t0 := clk.Now()
	_ = l.Wait(ctx)
	_ = l.Wait(ctx)
	if got := clk.Now().Sub(t0); got != 3*time.Second {
		t.Fatalf("two requests after idling took %v, want exactly one interval", got)
	}
}

func TestLimiterDelay(t *testing.T) {
	clk := newFakeClock()
	l := NewLimiter(clk, 3*time.Second)
	l.Delay(30 * time.Second)
	t0 := clk.Now()
	if err := l.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := clk.Now().Sub(t0); got != 30*time.Second {
		t.Fatalf("waited %v, want 30s", got)
	}
}

func TestLimiterContextCancel(t *testing.T) {
	l := NewLimiter(RealClock{}, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	_ = l.Wait(ctx) // first slot is free
	cancel()
	if err := l.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestSharedLimiter(t *testing.T) {
	a := SharedLimiter("test a", time.Second)
	if SharedLimiter("test a", time.Minute) != a {
		t.Error("same key returned another limiter")
	}
	if SharedLimiter("test b", time.Second) == a {
		t.Error("different key returned the same limiter")
	}
}
