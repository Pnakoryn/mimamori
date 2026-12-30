// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// blockingRunner announces its run and then blocks until release closes, or, when it
// honours its context, until that ends.
type blockingRunner struct {
	started, release chan struct{}
	honour           bool
}

func (r *blockingRunner) Run(ctx context.Context, opts orchestrator.Options) (*orchestrator.Result, error) {
	select {
	case r.started <- struct{}{}:
	default:
	}
	done := ctx.Done()
	if !r.honour {
		done = nil
	}
	select {
	case <-r.release:
	case <-done:
	}
	return &orchestrator.Result{Kind: opts.Kind}, ctx.Err()
}

// startWatched runs a scheduler around r under a watchdog whose clock is ahead by skew, and
// returns once a job is running.
func startWatched(t *testing.T, r *blockingRunner, skew time.Duration) (wd *watchdog, cancel func(), exits chan int, done chan error) {
	t.Helper()
	st, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sch := orchestrator.NewScheduler(r, st, orchestrator.Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour, Track: time.Hour}, log)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	exits = make(chan int, 1)
	wd = newWatchdog(sch.Stalled, log)
	wd.every, wd.grace = 5*time.Millisecond, 20*time.Millisecond
	wd.now = func() time.Time { return time.Now().Add(skew) }
	wd.exit = func(code int) { exits <- code }
	done = make(chan error, 1)
	go func() { done <- sch.Run(ctx) }()
	select {
	case <-r.started:
	case <-time.After(10 * time.Second):
		t.Fatal("no job started")
	}
	go wd.run(ctx, cancel)
	return wd, cancel, exits, done
}

func TestWatchdogForcesExit(t *testing.T) {
	r := &blockingRunner{started: make(chan struct{}, 1), release: make(chan struct{})}
	wd, _, exits, done := startWatched(t, r, orchestrator.JobLimit+time.Minute)
	select {
	case code := <-exits:
		if code == 0 || !wd.fired.Load() {
			t.Errorf("exit %d, fired %v", code, wd.fired.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a job that ignores its context did not force an exit")
	}
	select {
	case err := <-done:
		t.Error("the scheduler returned although its job ignores the context:", err)
		return
	default:
	}
	close(r.release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestWatchdogSilentOnShutdown(t *testing.T) {
	r := &blockingRunner{started: make(chan struct{}, 1), release: make(chan struct{}), honour: true}
	wd, cancel, exits, done := startWatched(t, r, 0)
	time.Sleep(50 * time.Millisecond) // several looks at a healthy job
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exits:
		t.Errorf("forced exit %d on a normal shutdown", code)
	case <-time.After(100 * time.Millisecond):
	}
	if wd.fired.Load() {
		t.Error("the watchdog fired on a normal shutdown")
	}
}

// One look is not enough: after a suspend the first one can see an old time.
func TestWatchdogNeedsTheSameStallTwice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var looks int
	wd := newWatchdog(func(time.Time) (orchestrator.Stall, bool) {
		looks++ // each look sees another stall
		return orchestrator.Stall{Since: time.Unix(int64(looks), 0)}, true
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	wd.every = 5 * time.Millisecond
	wd.run(ctx, cancel)
	if wd.fired.Load() || looks < 2 {
		t.Errorf("fired %v after %d looks", wd.fired.Load(), looks)
	}
}
