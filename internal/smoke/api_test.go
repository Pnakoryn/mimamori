// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// rateLimited answers 429 (Retry-After 1) for the first n requests, then 200. The client
// does not sleep: it checks that each wait is the Retry-After.
func rateLimited(t *testing.T, n int32) (*api, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= n {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limit: retry in 1s"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	wait := func(_ context.Context, d time.Duration) error {
		if d != time.Second {
			t.Errorf("waited %v, want the Retry-After of 1s", d)
		}
		return nil
	}
	return &api{base: srv.URL, http: srv.Client(), wait: wait}, &calls
}

// A second canary can draw a 429 from the outbound limit: the suite waits for Retry-After and asks again.
func TestAPIRetriesRateLimit(t *testing.T) {
	a, calls := rateLimited(t, 1)
	var out struct{ OK bool }
	if err := a.post(context.Background(), "/api/debug/canary", map[string]any{"test_torrent": true}, &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || calls.Load() != 2 {
		t.Errorf("ok %v after %d calls, want true after 2", out.OK, calls.Load())
	}
}

func TestAPIGivesUpOnRateLimit(t *testing.T) {
	a, calls := rateLimited(t, 100)
	err := a.get(context.Background(), "/api/doctor", nil)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusTooManyRequests {
		t.Fatalf("err = %v, want the 429", err)
	}
	if got := calls.Load(); got != rateRetries+1 {
		t.Errorf("%d calls, want %d", got, rateRetries+1)
	}
}

func TestRetryAfter(t *testing.T) {
	for h, want := range map[string]time.Duration{
		"1": time.Second, "7": 7 * time.Second, "0": time.Second, "-3": time.Second,
		"3600": time.Minute, "": 5 * time.Second, "soon": 5 * time.Second,
	} {
		if got := retryAfter(h); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", h, got, want)
		}
	}
}
