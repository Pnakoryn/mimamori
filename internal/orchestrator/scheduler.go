// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// RunRetention is how long finished runs are kept; their decisions go sooner (DecisionRetention).
const RunRetention = 30 * 24 * time.Hour

// DecisionRetention is how long the decisions of a run are kept. The decisions of each
// series' latest run stay whatever their age: the blocking cause reads them.
const DecisionRetention = 2 * 24 * time.Hour

// vacuumAfter is how many pruned decisions make the scheduler VACUUM the database once: only
// the first prune on an instance that kept 30 days deletes that many (about a million), and
// the file shrinks only through VACUUM (364 MB to 20 MB in 0.07 s on such a copy). An
// hourly prune deletes about an hour of decisions, whose pages the next runs reuse.
const vacuumAfter = 100_000

// AuditRetention is how long audit log entries are kept.
const AuditRetention = 90 * 24 * time.Hour

// busyRetry is how soon a job is tried again when another run held the lock.
const busyRetry = time.Minute

// The limits of Stalled. A waiting scheduler passes its loop at least every TuneEvery, so
// PassLimit is only reached when the loop itself hangs.
const (
	PassLimit = 5 * time.Minute // no pass of the loop while no job runs
	JobLimit  = 2 * time.Hour   // one job running, the pruning after a sync included
)

// Stall is what a stalled scheduler hangs in.
type Stall struct {
	Job   Kind      // the job in progress; empty when the loop hangs outside a job
	Since time.Time // start of that job, else the last pass of the loop
}

// Schedule holds the job intervals of `serve`.
type Schedule struct {
	Sync     time.Duration // AniList sync
	Feeds    time.Duration // uploader and category feeds
	Backfill time.Duration // targeted searches
	Track    time.Duration // download tracking
}

// ScheduleFrom maps the configuration to a Schedule; feeds run every planner.feed_interval.
func ScheduleFrom(c *config.Config) Schedule {
	return Schedule{
		Sync:     c.Schedule.AniListSync.Std(),
		Feeds:    c.Planner.FeedInterval.Std(),
		Backfill: c.Schedule.Backfill.Std(),
		Track:    c.Schedule.Track.Std(),
	}
}

// Runner runs one pipeline run (*Orchestrator).
type Runner interface {
	Run(ctx context.Context, opts Options) (*Result, error)
}

// Scheduler runs the jobs of `serve` on their intervals, one at a time.
type Scheduler struct {
	runner Runner
	st     *store.Store
	sched  Schedule
	log    *slog.Logger
	now    func() time.Time

	nextMu sync.Mutex
	next   map[Kind]time.Time

	// The progress of Run, read by Stalled from other goroutines. The times come from now,
	// so in production they carry the monotonic clock: a changed wall clock is no stall.
	progressMu sync.Mutex
	lastPass   time.Time // zero while Run is not running
	job        Kind      // empty between jobs
	jobStart   time.Time

	// AfterRun, when set, is called after every job (tests).
	AfterRun func(Kind, *Result, error)
	// Tune, when set, returns the intervals to use now; it is asked before every job and at
	// least every TuneEvery, so intervals changed in the web UI apply without a restart.
	Tune func(ctx context.Context) Schedule
	// Ready, when set, is asked before every job: while it answers false the scheduler runs
	// nothing (an instance that is not set up yet, docs/adr/0004-ui-tiers.md §5) and asks
	// again every ReadyEvery.
	Ready func(ctx context.Context) bool

	tuneEvery  time.Duration
	readyEvery time.Duration
}

// ReadyEvery is how often a scheduler that is not ready asks Ready again.
const ReadyEvery = 10 * time.Second

// TuneEvery is how often a waiting scheduler asks Tune for the intervals.
const TuneEvery = 30 * time.Second

// NewScheduler returns a Scheduler. log may be nil.
func NewScheduler(r Runner, st *store.Store, s Schedule, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Scheduler{runner: r, st: st, sched: s, log: log, now: time.Now, tuneEvery: TuneEvery, readyEvery: ReadyEvery}
}

// Next returns when each job is due next (empty before Run has started).
func (s *Scheduler) Next() map[Kind]time.Time {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	out := make(map[Kind]time.Time, len(s.next))
	for k, t := range s.next {
		out[k] = t
	}
	return out
}

func (s *Scheduler) publish(jobs []*job) {
	s.nextMu.Lock()
	defer s.nextMu.Unlock()
	s.next = make(map[Kind]time.Time, len(jobs))
	for _, j := range jobs {
		s.next[j.kind] = j.due
	}
}

// Stalled reports whether the scheduler is stuck at the time at: one job has run for more than
// JobLimit, or no job runs and the loop has not passed for PassLimit. It is false while Run is
// not running; waiting for the setup or for a due job, and a failed or postponed job, are
// passes like any other.
func (s *Scheduler) Stalled(at time.Time) (Stall, bool) {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	switch {
	case s.job != "":
		return Stall{Job: s.job, Since: s.jobStart}, at.Sub(s.jobStart) > JobLimit
	case !s.lastPass.IsZero():
		return Stall{Since: s.lastPass}, at.Sub(s.lastPass) > PassLimit
	}
	return Stall{}, false
}

// progress records a pass of the loop (job empty) or the start of a job.
func (s *Scheduler) progress(job Kind) {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	now := s.now()
	s.job = job
	if job == "" {
		s.lastPass = now
	} else {
		s.jobStart = now
	}
}

func (s *Scheduler) stopped() {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	s.lastPass, s.job = time.Time{}, ""
}

// job is one scheduled kind of run.
type job struct {
	kind  Kind
	every time.Duration
	// also are the run kinds that do this job's work too; their last start counts.
	also []Kind
	due  time.Time
	last time.Time // start of the last run of this job; zero when unknown
}

// retune applies new intervals: a job is due its new interval after its last start.
func (s *Scheduler) retune(ctx context.Context, jobs []*job) {
	if s.Tune == nil {
		return
	}
	sc := s.Tune(ctx)
	for _, j := range jobs {
		var every time.Duration
		switch j.kind {
		case KindSync:
			every = sc.Sync
		case KindBackfill:
			every = sc.Backfill
		case KindFeeds:
			every = sc.Feeds
		case KindTrack:
			every = sc.Track
		default:
			// Run and plan have no interval of their own: every stays zero.
		}
		if every <= 0 || every == j.every {
			continue
		}
		s.log.Info("interval changed", "job", j.kind, "from", j.every, "to", every)
		j.every = every
		if !j.last.IsZero() {
			j.due = j.last.Add(every)
		}
	}
	s.publish(jobs)
}

// Run runs the jobs until ctx ends, then returns after the job in progress has stopped
// (its context is cancelled; the dispatcher's crash safety covers an interrupted add).
// Jobs never overlap: they run one after another in this goroutine, in the order sync,
// backfill, feeds, track when several are due. A job is due its interval after its last
// start, also across restarts: the start times come from the runs history, so restarting
// the service does not repeat a sync or a backfill that just ran. Runs left unfinished by
// an earlier process are marked interrupted first.
func (s *Scheduler) Run(ctx context.Context) error {
	s.progress("") // the start-up queries below count against PassLimit
	defer s.stopped()
	now := s.now()
	if n, err := s.st.InterruptRuns(ctx, now, "interrupted: the process ended during the run"); err != nil {
		return err
	} else if n > 0 {
		s.log.Warn("marked runs of an earlier process as interrupted", "runs", n)
	}
	jobs := []*job{
		{kind: KindSync, every: s.sched.Sync, also: []Kind{KindRun}},
		{kind: KindBackfill, every: s.sched.Backfill, also: []Kind{KindRun}},
		{kind: KindFeeds, every: s.sched.Feeds, also: []Kind{KindRun}},
		{kind: KindTrack, every: s.sched.Track},
	}
	for _, j := range jobs {
		j.due = now
		if j.kind == KindTrack {
			continue // cheap, and its quiet runs leave no history
		}
		kinds := []string{string(j.kind)}
		for _, k := range j.also {
			kinds = append(kinds, string(k))
		}
		last, ok, err := s.st.LastRunStart(ctx, kinds...)
		if err != nil {
			return err
		}
		if ok {
			j.last = last
		}
		if ok && last.Add(j.every).After(now) {
			j.due = last.Add(j.every)
		}
		s.log.Info("scheduled", "job", j.kind, "every", j.every, "next", j.due.Format(time.RFC3339))
	}
	byKind := map[Kind]*job{}
	for _, j := range jobs {
		byKind[j.kind] = j
	}

	s.publish(jobs)
	timer := time.NewTimer(0)
	defer timer.Stop()
	<-timer.C
	idle := false
	for {
		s.progress("") // a new pass; the job of the previous one, pruning included, is over
		if s.Ready != nil && !s.Ready(ctx) {
			if !idle {
				s.log.Info("not set up yet: no job runs until the setup is complete")
				idle = true
				s.publish(nil)
			}
			timer.Reset(s.readyEvery)
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
			continue
		}
		if idle {
			s.log.Info("set up: the scheduled jobs start")
			idle = false
			s.publish(jobs)
		}
		s.retune(ctx, jobs)
		next := jobs[0]
		for _, j := range jobs[1:] {
			if j.due.Before(next.due) {
				next = j
			}
		}
		if wait := next.due.Sub(s.now()); wait > 0 {
			capped := wait > s.tuneEvery // without Tune too: the loop must keep passing
			if capped {
				wait = s.tuneEvery
			}
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
			if capped {
				continue // look at the intervals again before running anything
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		s.progress(next.kind)
		start := s.now()
		res, err := s.runner.Run(ctx, OptionsFor(next.kind))
		end := s.now()
		next.last = start
		next.due = start.Add(next.every)
		switch {
		case errors.Is(err, ErrBusy):
			next.due = end.Add(min(next.every, busyRetry))
			s.log.Info("job postponed: another run is in progress", "job", next.kind)
		case ctx.Err() != nil:
			s.log.Info("job stopped by shutdown", "job", next.kind)
		case err != nil:
			s.log.Error("job failed", "job", next.kind, "err", err)
		default:
			s.log.Info("job done", "job", next.kind, "run", res.RunID, "took", end.Sub(start).Round(time.Millisecond))
		}
		if next.kind == KindFeeds || next.kind == KindBackfill {
			// The pipeline tracked the downloads already.
			if t := byKind[KindTrack]; t.due.Before(end.Add(t.every)) {
				t.due, t.last = end.Add(t.every), end
			}
		}
		s.publish(jobs)
		if s.AfterRun != nil {
			s.AfterRun(next.kind, res, err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if next.kind == KindSync {
			if n, err := s.st.PruneRuns(ctx, end.Add(-RunRetention)); err != nil {
				s.log.Warn("pruning the run history failed", "err", err)
			} else if n > 0 {
				s.log.Info("pruned the run history", "runs", n)
			}
			if n, err := s.st.PruneDecisions(ctx, end.Add(-DecisionRetention)); err != nil {
				s.log.Warn("pruning the decision log failed", "err", err)
			} else if n > 0 {
				s.log.Info("pruned the decision log", "decisions", n)
				if n >= vacuumAfter {
					start := s.now()
					if err := s.st.Vacuum(ctx); err != nil {
						s.log.Warn("compacting the database failed", "err", err)
					} else {
						s.log.Info("compacted the database", "took", s.now().Sub(start).Round(time.Millisecond))
					}
				}
			}
			if n, err := s.st.PruneAudit(ctx, end.Add(-AuditRetention)); err != nil {
				s.log.Warn("pruning the audit log failed", "err", err)
			} else if n > 0 {
				s.log.Info("pruned the audit log", "entries", n)
			}
		}
	}
}
