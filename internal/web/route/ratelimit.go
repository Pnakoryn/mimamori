// SPDX-License-Identifier: GPL-3.0-or-later

package route

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// The per-token rate limit of ADR 0005 §4.2, reduced to the outbound class by ADR 0006 §8.
// It applies to /api and /mcp alike: a token that is used by a script or an agent cannot
// hammer the outside systems behind it. Tokens belong to the owner, so reads and writes
// are not limited; only calls that reach nyaa, AniList or the download client
// need a limit, to protect the sources. The numbers are constants, not options.

// RateClass says how expensive a call is. Every route and tool names one; the zero class is
// refused (fail closed), so a tool that forgets its class cannot be called.
type RateClass int

// The rate classes; the zero class is none.
const (
	RateUnlimited RateClass = iota + 1 // reads and writes: not limited (ADR 0006 §8)
	RateOutbound                       // calls that reach nyaa, AniList or the download client: 6 a minute, burst 4
)

// OutboundBurst is the burst of RateOutbound: enough for the follow flow of
// docs/AGENTS.md (search_catalog, follow_series, run_now, get_series) in a row
// even if every call of it were outbound.
const OutboundBurst = 4

// limitFor returns the limit and burst of a class; the zero class gets nothing, so a
// call without a class is refused (fail closed).
func limitFor(c RateClass) (rate.Limit, int) {
	switch c {
	case RateUnlimited:
		return rate.Inf, 1 // an infinite limit ignores the burst; 0 would mean "refused"
	case RateOutbound:
		return rate.Every(time.Minute / 6), OutboundBurst
	}
	return 0, 0
}

// Limiter holds one bucket per token and class. Tokens are few and named, so the
// maps are never pruned.
type Limiter struct {
	mu      sync.Mutex
	buckets map[tokenBucket]*rate.Limiter
	// noted is when a refusal of the bucket was last written to the audit log.
	noted map[tokenBucket]time.Time
}

type tokenBucket struct {
	user  string
	class RateClass
}

// Allow takes one call from each of the buckets of user and classes. When one bucket is
// empty it takes nothing and returns that class, how long until the call is allowed, and
// whether the refusal should be audited (at most once per token and class a minute).
func (l *Limiter) Allow(user string, classes []RateClass, now time.Time) (ok bool, limited RateClass, wait time.Duration, audit bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets, l.noted = map[tokenBucket]*rate.Limiter{}, map[tokenBucket]time.Time{}
	}
	if len(classes) == 0 {
		return false, 0, time.Minute, false // fail closed
	}
	var taken []*rate.Reservation
	refuse := func(k tokenBucket, d time.Duration) (bool, RateClass, time.Duration, bool) {
		for _, t := range taken {
			t.CancelAt(now)
		}
		first := now.Sub(l.noted[k]) >= time.Minute
		if first {
			l.noted[k] = now
		}
		return false, k.class, d, first
	}
	for _, c := range classes {
		k := tokenBucket{user, c}
		lim, burst := limitFor(c)
		if burst == 0 {
			return refuse(k, time.Minute)
		}
		b := l.buckets[k]
		if b == nil {
			b = rate.NewLimiter(lim, burst)
			l.buckets[k] = b
		}
		res := b.ReserveN(now, 1)
		if !res.OK() {
			return refuse(k, time.Minute)
		}
		if d := res.DelayFrom(now); d > 0 {
			res.CancelAt(now)
			return refuse(k, d)
		}
		taken = append(taken, res)
	}
	return true, 0, 0, false
}

func (c RateClass) String() string {
	switch c {
	case RateUnlimited:
		return "unlimited"
	case RateOutbound:
		return "outbound"
	}
	return "none"
}
