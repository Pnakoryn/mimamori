// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// fakeRunner records the kinds it runs and fails the test if two runs overlap.
type fakeRunner struct {
	t       *testing.T
	mu      sync.Mutex
	running bool
	kinds   []Kind
	took    time.Duration
}

func (f *fakeRunner) Run(ctx context.Context, opts Options) (*Result, error) {
	f.mu.Lock()
	if f.running {
		f.t.Error("runs overlap")
	}
	f.running = true
	f.kinds = append(f.kinds, opts.Kind)
	f.mu.Unlock()
	select {
	case <-time.After(f.took):
	case <-ctx.Done():
	}
	f.mu.Lock()
	f.running = false
	f.mu.Unlock()
	return &Result{Kind: opts.Kind}, ctx.Err()
}

// runScheduler runs s until stop returns true for the kinds run so far, then shuts it down
// and checks that Run returned and left no goroutine behind.
func runScheduler(t *testing.T, s *Scheduler, stop func([]Kind) bool) []Kind {
	t.Helper()
	opts := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var kinds []Kind
	s.AfterRun = func(k Kind, _ *Result, _ error) {
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, k)
		if stop(kinds) {
			cancel()
		}
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatal("scheduler did not finish")
	}
	cancel()
	goleak.VerifyNone(t, opts)
	mu.Lock()
	defer mu.Unlock()
	return kinds
}

func count(kinds []Kind, k Kind) int {
	n := 0
	for _, x := range kinds {
		if x == k {
			n++
		}
	}
	return n
}

func TestSchedulerOrderAndIntervals(t *testing.T) {
	e := newEnv(t, true)
	fr := &fakeRunner{t: t, took: 2 * time.Millisecond}
	s := NewScheduler(fr, e.st, Schedule{Sync: 400 * time.Millisecond, Feeds: 60 * time.Millisecond,
		Backfill: 300 * time.Millisecond, Track: 20 * time.Millisecond}, nil)
	kinds := runScheduler(t, s, func(k []Kind) bool { return count(k, KindFeeds) >= 4 })
	if !slices.Equal(kinds[:4], []Kind{KindSync, KindBackfill, KindFeeds, KindTrack}) {
		t.Errorf("first jobs %v", kinds[:4])
	}
	if n := count(kinds, KindSync); n != 1 {
		t.Errorf("sync ran %d times within its interval: %v", n, kinds)
	}
	if count(kinds, KindTrack) < 2 {
		t.Errorf("track did not repeat: %v", kinds)
	}
}

// After a sync the scheduler prunes the decisions older than DecisionRetention; the
// run itself stays.
func TestSchedulerPrunesDecisions(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	old, err := e.st.StartRun(ctx, string(KindFeeds), true, time.Now().Add(-DecisionRetention-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishRun(ctx, old, time.Now().Add(-DecisionRetention), nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveDecisions(ctx, []store.Decision{{RunID: old, InfoHash: "aa", Verdict: store.VerdictRejected}}); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{t: t}
	s := NewScheduler(fr, e.st, Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour, Track: time.Hour}, nil)
	runScheduler(t, s, func(k []Kind) bool { return len(k) >= 2 }) // the prune follows the sync
	if ds, err := e.st.ListDecisions(ctx, old); err != nil || len(ds) != 0 {
		t.Errorf("decisions of a run older than 2 days: %v %v, want none", ds, err)
	}
	if runs, err := e.st.ListRuns(ctx, 0); err != nil || !slices.ContainsFunc(runs, func(r store.Run) bool { return r.ID == old }) {
		t.Errorf("the run itself is gone: %v %v", runs, err)
	}
}

func TestSchedulerResumesFromHistory(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	// A full `run` just finished, and an earlier process died during a feeds run.
	id, err := e.st.StartRun(ctx, string(KindRun), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishRun(ctx, id, time.Now(), nil, ""); err != nil {
		t.Fatal(err)
	}
	stale, err := e.st.StartRun(ctx, string(KindFeeds), true, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{t: t}
	s := NewScheduler(fr, e.st, Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour,
		Track: 10 * time.Millisecond}, nil)
	kinds := runScheduler(t, s, func(k []Kind) bool { return len(k) >= 3 })
	for _, k := range kinds {
		if k != KindTrack {
			t.Errorf("%s ran although `run` covered it: %v", k, kinds)
		}
	}
	next := s.Next()
	if len(next) != 4 || !next[KindSync].After(time.Now()) {
		t.Errorf("Next() = %v; sync is not due for an hour", next)
	}
	runs, err := e.st.ListRuns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.ID == stale && (r.FinishedAt == nil || r.Error == "") {
			t.Errorf("stale run not marked interrupted: %+v", r)
		}
	}
}

// A first start with the default configuration (dry_run on, no AniList token yet) must
// not touch the download client or the library, and must not search either.
func TestFreshInstallIsHarmless(t *testing.T) {
	e := newEnv(t, true)
	e.al.err = anilist.ErrNoToken
	before := tree(t, e.root)
	// Tracking is pushed back after every feeds and backfill run, so it only gets a turn
	// while no pipeline job is overdue. The pipeline intervals are long against the run
	// time: under -race on a 2-core CI runner one run can take more than 150 ms, and with
	// shorter intervals some pipeline job was always due and tracking never ran.
	s := NewScheduler(e.orc, e.st, Schedule{Sync: 900 * time.Millisecond, Feeds: 450 * time.Millisecond,
		Backfill: 600 * time.Millisecond, Track: time.Millisecond}, nil)
	runScheduler(t, s, func(k []Kind) bool {
		return count(k, KindSync) >= 2 && count(k, KindFeeds) >= 2 && count(k, KindBackfill) >= 2 &&
			count(k, KindTrack) >= 1
	})
	if n := e.dl.calls(); n != 0 {
		t.Errorf("download client called %d times", n)
	}
	if n := e.src.requests(); n != 0 {
		t.Errorf("searched %d times with an empty catalog", n)
	}
	if after := tree(t, e.root); !slices.Equal(before, after) {
		t.Errorf("library changed:\n%v\n%v", before, after)
	}
	ctx := context.Background()
	if dls, _ := e.st.ListDownloads(ctx); len(dls) != 0 {
		t.Errorf("downloads recorded: %v", dls)
	}
	runs, err := e.st.ListRuns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if !r.DryRun || r.FinishedAt == nil {
			t.Errorf("run %+v", r)
		}
	}
}

func TestSchedulerShutdownStopsRunningJob(t *testing.T) {
	e := newEnv(t, true)
	e.al.block = make(chan struct{}) // the sync hangs until cancelled
	defer close(e.al.block)
	s := NewScheduler(e.orc, e.st, Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour, Track: time.Hour}, nil)
	opts := goleak.IgnoreCurrent()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	for {
		e.al.mu.Lock()
		started := e.al.calls > 0
		e.al.mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown hangs")
	}
	goleak.VerifyNone(t, opts)
	runs, err := e.st.ListRuns(context.Background(), 0)
	if err != nil || len(runs) != 1 || runs[0].FinishedAt == nil || runs[0].Error == "" {
		t.Errorf("interrupted sync: %+v %v", runs, err)
	}
}

func tree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() { // NTFS updates directory times lazily
			out = append(out, p+"/")
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s %d %s", p, info.Size(), info.ModTime()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSchedulerFollowsChangedIntervals(t *testing.T) {
	e := newEnv(t, true)
	fr := &fakeRunner{t: t}
	var mu sync.Mutex
	sc := Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour, Track: time.Hour}
	s := NewScheduler(fr, e.st, sc, nil)
	s.tuneEvery = 5 * time.Millisecond
	s.Tune = func(context.Context) Schedule {
		mu.Lock()
		defer mu.Unlock()
		return sc
	}
	// After the first round (every job is due at the start) the user shortens the track
	// interval from an hour to 10ms: the waiting scheduler picks it up without a restart.
	go func() {
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		sc.Track = 10 * time.Millisecond
		mu.Unlock()
	}()
	kinds := runScheduler(t, s, func(k []Kind) bool { return count(k, KindTrack) >= 4 })
	if count(kinds, KindFeeds) != 1 || count(kinds, KindSync) != 1 {
		t.Errorf("the unchanged jobs ran again: %v", kinds)
	}
}

// A per-series search done by hand is not a sync, feeds or backfill run: the schedule stays.
func TestSchedulerIgnoresSeriesRuns(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	id, err := e.st.StartRun(ctx, string(KindSeries), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishRun(ctx, id, time.Now(), nil, ""); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{t: t}
	s := NewScheduler(fr, e.st, Schedule{Sync: time.Hour, Feeds: time.Hour, Backfill: time.Hour,
		Track: time.Hour}, nil)
	kinds := runScheduler(t, s, func(k []Kind) bool { return len(k) >= 3 })
	for _, k := range []Kind{KindSync, KindBackfill, KindFeeds} {
		if count(kinds, k) != 1 {
			t.Errorf("%s did not run at once after a series run: %v", k, kinds)
		}
	}
}

// fakeClock is the injected time of the stall tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

// stallScheduler is a scheduler on a fake clock that looks at its loop every millisecond;
// start runs it and returns the function that shuts it down.
func stallScheduler(t *testing.T, r Runner) (s *Scheduler, c *fakeClock, start func() func()) {
	t.Helper()
	e := newEnv(t, true)
	c = &fakeClock{t: time.Now()}
	s = NewScheduler(r, e.st, Schedule{Sync: 24 * time.Hour, Feeds: 24 * time.Hour, Backfill: 24 * time.Hour, Track: 24 * time.Hour}, nil)
	s.now, s.tuneEvery, s.readyEvery = c.now, time.Millisecond, time.Millisecond
	return s, c, func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		return func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			if st, stalled := s.Stalled(c.add(24 * time.Hour)); stalled {
				t.Errorf("stalled after Run returned: %+v", st)
			}
		}
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler did not get there")
		panic("unreachable")
	}
}

// Waiting for the setup and waiting for a job due hours from now keep the loop passing,
// with and without Tune: more than PassLimit of waiting is no stall.
func TestSchedulerWaitingIsNoStall(t *testing.T) {
	for _, ready := range []bool{false, true} {
		t.Run(fmt.Sprintf("ready=%v", ready), func(t *testing.T) {
			s, c, start := stallScheduler(t, &fakeRunner{t: t})
			if _, stalled := s.Stalled(c.add(time.Hour)); stalled {
				t.Error("stalled before Run")
			}
			passes := make(chan bool, 100)
			n := 0
			s.Ready = func(context.Context) bool {
				// One minute passes between two looks; the loop has just passed before each.
				if n < 20 {
					_, stalled := s.Stalled(c.add(time.Minute))
					passes <- stalled
					n++
				}
				return ready
			}
			defer start()()
			for i := range 20 {
				if receive(t, passes) {
					t.Fatalf("stalled on pass %d", i)
				}
			}
		})
	}
}

func TestSchedulerStalledJob(t *testing.T) {
	r := &stuckRunner{started: make(chan Kind, 10), release: make(chan struct{})}
	s, c, start := stallScheduler(t, r)
	stop := start()
	kind := receive(t, r.started)
	since := c.now()
	if st, stalled := s.Stalled(since.Add(JobLimit)); stalled {
		t.Errorf("stalled within the limit: %+v", st)
	}
	st, stalled := s.Stalled(since.Add(JobLimit + time.Second))
	if !stalled || st.Job != kind || !st.Since.Equal(since) {
		t.Errorf("over the limit: %+v %v, want %s since %v", st, stalled, kind, since)
	}
	close(r.release)
	stop()
}

func TestSchedulerStalledLoop(t *testing.T) {
	s, c, start := stallScheduler(t, &fakeRunner{t: t})
	hung, release := make(chan struct{}, 1), make(chan struct{})
	s.Ready = func(context.Context) bool {
		select {
		case hung <- struct{}{}:
		default:
		}
		<-release
		return false
	}
	stop := start()
	receive(t, hung)
	since := c.now()
	if st, stalled := s.Stalled(since.Add(PassLimit)); stalled {
		t.Errorf("stalled within the limit: %+v", st)
	}
	st, stalled := s.Stalled(since.Add(PassLimit + time.Second))
	if !stalled || st.Job != "" || !st.Since.Equal(since) {
		t.Errorf("no pass for too long: %+v %v", st, stalled)
	}
	close(release)
	stop()
}

// stuckRunner blocks every run until release closes, whatever its context says.
type stuckRunner struct {
	started chan Kind
	release chan struct{}
}

func (r *stuckRunner) Run(_ context.Context, opts Options) (*Result, error) {
	r.started <- opts.Kind
	<-r.release
	return &Result{Kind: opts.Kind}, nil
}
