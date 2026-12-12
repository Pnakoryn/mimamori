// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Clock abstracts time so a Limiter can be tested without sleeping.
type Clock interface {
	Now() time.Time
	// Sleep blocks for d or until ctx is done.
	Sleep(ctx context.Context, d time.Duration) error
}

// RealClock is the Clock of the wall time.
type RealClock struct{}

// Now is time.Now.
func (RealClock) Now() time.Time { return time.Now() }

// Sleep waits d or until ctx is done.
func (RealClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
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

// Limiter spaces requests at least interval apart. Callers reserve consecutive
// slots, so concurrent callers queue up in order and the rate holds process-wide.
type Limiter struct {
	clock    Clock
	interval time.Duration

	mu   sync.Mutex
	next time.Time // earliest start of the next slot
}

// NewLimiter returns a Limiter with the given gap between two requests.
func NewLimiter(c Clock, interval time.Duration) *Limiter {
	return &Limiter{clock: c, interval: interval}
}

var (
	sharedMu       sync.Mutex
	sharedLimiters = map[string]*Limiter{}
)

// SharedLimiter returns the process-wide real-time Limiter for key (for example "nyaa host"),
// creating it on the first call. The interval of the first call wins; later calls with
// another interval get the same Limiter.
func SharedLimiter(key string, interval time.Duration) *Limiter {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	l, ok := sharedLimiters[key]
	if !ok {
		l = NewLimiter(RealClock{}, interval)
		sharedLimiters[key] = l
	}
	return l
}

// Wait blocks until the caller may send a request.
func (l *Limiter) Wait(ctx context.Context) error {
	l.mu.Lock()
	now := l.clock.Now()
	slot := now
	if l.next.After(slot) {
		slot = l.next
	}
	l.next = slot.Add(l.interval)
	l.mu.Unlock()
	return l.clock.Sleep(ctx, slot.Sub(now))
}

// Delay pushes the next free slot out to at least d from now (used after 429/5xx).
func (l *Limiter) Delay(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.clock.Now().Add(d); t.After(l.next) {
		l.next = t
	}
}

// ParseRetryAfter reads a Retry-After header (delta-seconds or an HTTP date) relative
// to now; 0 when absent or invalid.
func ParseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(max(n, 0)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

// LooksLikeHTML reports whether body is an HTML page (a protection page, a login form, a
// reverse proxy's error) rather than the XML or JSON a source serves.
func LooksLikeHTML(body []byte) bool {
	head := bytes.ToLower(bytes.TrimSpace(body[:min(len(body), 512)]))
	return bytes.HasPrefix(head, []byte("<!doctype html")) || bytes.HasPrefix(head, []byte("<html"))
}
