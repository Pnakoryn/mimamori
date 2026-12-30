// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
)

const (
	// watchdogEvery is how often serve looks for a stuck scheduler.
	watchdogEvery = 30 * time.Second
	// watchdogGrace is how long the shutdown after a stall may take before the process is
	// ended; below TimeoutStopSec=60 of deploy/mimamori.service.
	watchdogGrace = 30 * time.Second
)

// errStalled is what serve returns after the watchdog stopped it.
var errStalled = errors.New("the scheduler was stuck; exiting so that the supervisor restarts the service")

// watchdog stops serve when the scheduler is stuck, so that systemd or Docker restarts it.
type watchdog struct {
	stalled      func(time.Time) (orchestrator.Stall, bool) // (*orchestrator.Scheduler).Stalled
	now          func() time.Time
	every, grace time.Duration
	exit         func(code int) // os.Exit
	log          *slog.Logger
	fired        atomic.Bool
}

func newWatchdog(stalled func(time.Time) (orchestrator.Stall, bool), log *slog.Logger) *watchdog {
	return &watchdog{stalled: stalled, now: time.Now, every: watchdogEvery, grace: watchdogGrace, exit: os.Exit, log: log}
}

// run looks until ctx ends. A stall counts when two looks in a row see the same one, so a
// process that was suspended gets one interval to move on. It then cancels serve and ends the
// process after the grace period: the stuck job, or a deferred close behind it, may ignore
// the cancellation. Nothing disarms that exit; a shutdown that finishes ends the process first.
func (w *watchdog) run(ctx context.Context, cancel func()) {
	tick := time.NewTicker(w.every)
	defer tick.Stop()
	var seen orchestrator.Stall
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		stall, stalled := w.stalled(w.now())
		if !stalled {
			seen = orchestrator.Stall{}
			continue
		}
		if stall != seen {
			seen = stall
			continue
		}
		if ctx.Err() != nil {
			return // already shutting down
		}
		w.fired.Store(true)
		time.AfterFunc(w.grace, func() { w.exit(1) }) // armed before logging, which can block too
		job := string(stall.Job)
		if job == "" {
			job = "none"
		}
		w.log.Error("the scheduler is stuck: shutting down, forced after the grace period",
			"job", job, "since", stall.Since.Format(time.RFC3339), "grace", w.grace)
		cancel()
		return
	}
}
