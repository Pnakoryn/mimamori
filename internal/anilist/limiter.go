// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// limiter tracks AniList's X-RateLimit-* headers and tells callers how long
// to wait before the next request. Unknown state means no wait.
type limiter struct {
	now func() time.Time

	mu        sync.Mutex
	remaining int
	known     bool
	reset     time.Time // end of the current window
	blocked   time.Time // hard block from Retry-After
}

// wait returns how long to wait before sending a request.
func (l *limiter) wait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	until := l.blocked
	if l.known && l.remaining <= 0 && l.reset.After(until) {
		until = l.reset
	}
	if d := until.Sub(l.now()); d > 0 {
		return d
	}
	if l.known && l.remaining <= 0 {
		l.known = false // window has passed
	}
	return 0
}

func (l *limiter) blockFor(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.now().Add(d); t.After(l.blocked) {
		l.blocked = t
	}
}

func (l *limiter) observe(h http.Header) {
	rem, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remaining, l.known = rem, true
	if rs, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && rs > 0 {
		l.reset = time.Unix(rs, 0)
	} else {
		l.reset = l.now().Add(time.Minute)
	}
}

var (
	limitersMu sync.Mutex
	limiters   = map[string]*limiter{}
)

// limiterFor returns the rate limiter shared by every client of an endpoint. AniList limits
// per IP address, so the list and the metadata instance (or two accounts) must wait on the
// same window rather than each assume they have all of it.
func limiterFor(url string, now func() time.Time) *limiter {
	if url == "" {
		url = Endpoint
	}
	if now == nil {
		now = time.Now
	}
	limitersMu.Lock()
	defer limitersMu.Unlock()
	l, ok := limiters[url]
	if !ok {
		l = &limiter{now: now}
		limiters[url] = l
	}
	return l
}
