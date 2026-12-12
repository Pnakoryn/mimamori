// SPDX-License-Identifier: GPL-3.0-or-later

// Package smoke is the functional smoke suite of a deployed instance (docs/DESIGN.md §6):
// it checks through the instance's API, with an API token, that the deployment actually works
// on the real setup. The checks are: connections (the doctor), list handling against AniList's
// own list, the library after a scan against the last successful run, the sanity of a dry
// plan, a download canary through the real dispatch path, and that the suite leaves no trace.
//
// The suite never changes the mode: the plan is a preview (a dry run), and the canary torrent
// is added stopped, tagged mimamori-canary, and removed with its data by the instance in the
// same request (POST /api/debug/canary).
package smoke

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/gates"
)

// Defaults of Config.
const (
	DefaultPlanTimeout = 20 * time.Minute
	DefaultMaxWanted   = 500
	DefaultTolerance   = 0.02
	DefaultMaxGrowth   = 3
)

// AniListSource fetches the user's list from AniList directly: the media ids with their list
// status, for the given statuses.
type AniListSource interface {
	List(ctx context.Context, statuses []string) (user string, entries map[int64]string, err error)
}

// Config configures a run of the suite.
type Config struct {
	// BaseURL is the instance, e.g. http://192.0.2.23:8085; Token an API token.
	BaseURL string
	Token   string
	HTTP    *http.Client
	// AniList fetches the list directly; nil compares the list with the baseline only.
	AniList AniListSource
	// Baseline is the last successful run (nil: the first run).
	Baseline *Baseline
	// Allow are doctor checks (shell globs) that may warn or skip.
	Allow []string
	// PlanTimeout is the time budget of the plan preview; NoSync plans without an AniList sync.
	PlanTimeout time.Duration
	NoSync      bool
	// MaxWanted caps the wanted episodes over all series.
	MaxWanted int
	// Tolerance is how far the identified ratio may fall below the baseline's; MaxGrowth how
	// many more series needing attention or unmapped folders fail the library check.
	Tolerance float64
	MaxGrowth int
	// NoCanary skips the download canary (and the second run of the idempotency check).
	NoCanary bool
	// QBitRoot, when set, is the library root as qBittorrent sees it (e.g. Z:\Anime): the
	// canary's save path must lie below it.
	QBitRoot string
	// Poll is the interval of the plan polling (default 3 s); Log gets progress lines.
	Poll time.Duration
	Log  io.Writer
	Now  func() time.Time
}

func (c *Config) defaults() {
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	if c.PlanTimeout <= 0 {
		c.PlanTimeout = DefaultPlanTimeout
	}
	if c.MaxWanted == 0 {
		c.MaxWanted = DefaultMaxWanted
	}
	if c.Tolerance == 0 {
		c.Tolerance = DefaultTolerance
	}
	if c.MaxGrowth == 0 {
		c.MaxGrowth = DefaultMaxGrowth
	}
	if c.Poll <= 0 {
		c.Poll = 3 * time.Second
	}
	if c.Log == nil {
		c.Log = io.Discard
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
}

// Run runs the suite. It returns an error only for a bad configuration; everything the
// instance does wrong is in the report.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	cfg.defaults()
	if cfg.BaseURL == "" {
		return nil, errors.New("smoke: no instance URL")
	}
	r := &runner{cfg: cfg, api: &api{base: cfg.BaseURL, token: cfg.Token, http: cfg.HTTP}}
	return r.run(ctx), nil
}

type runner struct {
	cfg Config
	api *api
	rep *Report
}

func (r *runner) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.cfg.Log, "smoke: "+format+"\n", args...)
}

// timed runs fn and records its check with the time it took.
func (r *runner) timed(fn func() Check) {
	start := time.Now()
	c := fn()
	c.Ms = time.Since(start).Milliseconds()
	if c.Details == nil {
		c.Details = []string{}
	}
	r.rep.Checks = append(r.rep.Checks, c)
	r.rep.Status = worse(r.rep.Status, c.Status)
	r.logf("%-12s %s: %s", c.Name, strings.ToUpper(string(c.Status)), c.Summary)
}

func (r *runner) skipped(name, why string) {
	r.rep.Checks = append(r.rep.Checks, Check{Name: name, Status: Skip, Summary: why, Details: []string{}})
	r.rep.Status = worse(r.rep.Status, Skip)
}

func (r *runner) run(ctx context.Context) *Report {
	r.rep = &Report{Instance: r.cfg.BaseURL, Started: r.cfg.Now().UTC(), Status: Pass, Checks: []Check{}}
	if b := r.cfg.Baseline; b != nil {
		r.rep.ComparedWith = &BaselineRef{AppVersion: b.AppVersion, At: b.At}
	}
	defer func() { r.rep.Finished = r.cfg.Now().UTC() }()

	// --- 1. connections
	var start statusBody
	reachable := true
	r.timed(func() Check {
		var h struct {
			Status string `json:"status"`
		}
		if err := r.api.get(ctx, "/healthz", &h); err != nil || h.Status != "ok" {
			reachable = false
			c := Check{Name: CheckConnections}
			c.note(Fail, "healthz: %v (status %q)", err, h.Status)
			c.Summary = "instance unreachable"
			return c
		}
		if err := r.api.get(ctx, "/api/status", &start); err != nil {
			reachable = false
			c := Check{Name: CheckConnections}
			c.note(Fail, "status: %v", err)
			c.Summary = "API unusable (token missing or wrong?)"
			return c
		}
		r.rep.AppVersion, r.rep.Mode = start.Version, start.Mode
		var d doctorBody
		err := r.api.get(ctx, "/api/doctor", &d)
		return checkConnections(&d, err, r.cfg.Allow)
	})
	if !reachable {
		for _, n := range []string{CheckList, CheckLibrary, CheckPlan, CheckPages, CheckCanary, CheckIdempotency} {
			r.skipped(n, "not run: the instance or its API is unusable")
		}
		return r.rep
	}

	// --- the plan preview: syncs (unless NoSync) and scans first, so it feeds every check.
	planStart := time.Now()
	job, jobErr := r.plan(ctx)
	elapsed := time.Since(planStart)
	var plan *Plan
	if job != nil {
		plan = job.Plan
	}
	steps := func() []Step {
		if plan != nil {
			return plan.Steps
		}
		if job != nil {
			return job.Steps
		}
		return nil
	}()

	st := r.load(ctx, plan)

	// --- 2. list
	r.timed(func() Check {
		in := listInput{Series: st.series, SyncStep: stepOf(steps, "sync"), Baseline: r.cfg.Baseline,
			Statuses: st.settings.AniListStatuses}
		if st.seriesErr != nil {
			c := Check{Name: CheckList}
			c.note(Fail, "series: %v", st.seriesErr)
			return c
		}
		older := false
		if len(in.Statuses) == 0 {
			// An instance older than the suite does not report them: assume the default.
			in.Statuses, older = []string{"CURRENT", "REPEATING", "PLANNING"}, true
		}
		if r.cfg.AniList != nil {
			in.User, in.AniList, in.AniListErr = r.cfg.AniList.List(ctx, in.Statuses)
		}
		st.anilistCount = len(in.AniList)
		c := checkList(in)
		if older {
			c.note(Warn, "the instance does not report anilist.statuses (older than the suite); assumed %s",
				strings.Join(in.Statuses, ", "))
		}
		return c
	})

	// --- 3. library
	r.timed(func() Check {
		var attention []Series
		for _, s := range st.series {
			if len(s.Attention) > 0 {
				attention = append(attention, s)
			}
		}
		scan := stepOf(steps, "scan")
		libErr, older := st.libraryErr, false
		var ae *apiError
		if errors.As(libErr, &ae) && ae.Status == http.StatusNotFound && scan != nil {
			// An instance older than the suite has no GET /api/library: read the scan step.
			if l, ok := libraryFromScan(scan.Summary, len(attention)); ok {
				st.library, st.libraryErr, libErr, older = l, nil, nil, true
			}
		}
		c := checkLibrary(libraryInput{Library: st.library, LibraryErr: errors.Join(libErr, st.detailsErr),
			Scan: scan, Attention: attention, PresentTotal: st.presentTotal(), Baseline: r.cfg.Baseline,
			Tolerance: r.cfg.Tolerance, MaxGrowth: r.cfg.MaxGrowth})
		if older {
			c.note(Warn, "the instance has no GET /api/library (older than the suite): counts from the scan step %q", scan.Summary)
		}
		return c
	})

	// --- 4. plan sanity
	r.timed(func() Check {
		c := checkPlan(planInput{Job: job, JobErr: jobErr, Elapsed: elapsed, Budget: r.cfg.PlanTimeout, Sync: !r.cfg.NoSync,
			Details: st.details, Series: st.series, Decisions: st.decisions, Groups: st.groups, Prefer: st.prefer,
			Criteria: st.settings.Ranking.Criteria, Gates: st.gateCfg, MaxWanted: r.cfg.MaxWanted, Baseline: r.cfg.Baseline})
		for _, err := range []error{st.detailsErr, st.decisionsErr, st.extraErr} {
			if err != nil {
				c.note(Fail, "%v", err)
			}
		}
		return c
	})

	// --- 5. canary and 6. idempotency
	before, snapErr := r.snapshot(ctx)
	var first *CanaryResult
	if r.cfg.NoCanary {
		r.skipped(CheckCanary, "skipped (--no-canary)")
	} else {
		var err error
		r.timed(func() Check {
			first, err = r.canary(ctx, plan)
			return checkCanary(first, err, r.cfg.QBitRoot)
		})
	}
	r.timed(func() Check {
		in := idempotencyInput{Start: start, Before: before, SnapErr: snapErr, Canary: !r.cfg.NoCanary}
		if !in.Canary {
			if s, err := r.snapshot(ctx); err == nil {
				in.Before = s
			}
			return checkIdempotency(in)
		}
		var err error
		in.After, err = r.snapshot(ctx)
		in.SnapErr = errors.Join(in.SnapErr, err)
		in.Second, in.SecondErr = r.canary(ctx, plan)
		in.Again, err = r.snapshot(ctx)
		in.SnapErr = errors.Join(in.SnapErr, err)
		for _, c := range []*CanaryResult{first, in.Second} {
			if c != nil {
				in.Hashes = append(in.Hashes, c.InfoHash)
			}
		}
		return checkIdempotency(in)
	})

	// --- 7. page timings (GET only)
	r.timed(func() Check {
		c, pages := checkPages(ctx, r.api, busiestSeries(st.details), r.cfg.Baseline)
		st.pages = pages
		return c
	})

	if !r.rep.Failed() && st.seriesErr == nil && st.libraryErr == nil && st.detailsErr == nil {
		r.rep.Baseline = st.baseline(r.cfg.BaseURL, r.rep.AppVersion, r.cfg.Now().UTC())
	}
	return r.rep
}

// planBusy is the error of a preview that lost the instance's single-flight to another run
// (a scheduled job) after POST /api/debug/plan accepted it.
const planBusy = "another run is in progress"

// plan starts a plan preview and polls it until it is done or the time budget is spent. The
// instance runs one thing at a time: while another run is in progress (a 409, or a preview
// that lost the race to a scheduled job) the suite waits and starts it again.
func (r *runner) plan(ctx context.Context) (*PlanJob, error) {
	deadline := time.Now().Add(r.cfg.PlanTimeout)
	path := "/api/debug/plan?sync=true"
	if r.cfg.NoSync {
		path = "/api/debug/plan"
	}
	for {
		var job PlanJob
		err := r.api.post(ctx, path, nil, &job)
		var ae *apiError
		switch {
		case err == nil:
		case errors.As(err, &ae) && ae.Status == http.StatusConflict:
			if err := r.waitBusy(ctx, deadline, "plan", ae.Body); err != nil {
				return nil, err
			}
			continue
		default:
			return nil, err
		}
		id := job.ID
		r.logf("plan preview %d started", id)
		for job.State == "running" {
			if time.Now().After(deadline) {
				return &job, nil
			}
			if err := sleep(ctx, r.cfg.Poll); err != nil {
				return nil, err
			}
			if err := r.api.get(ctx, "/api/debug/plan", &job); err != nil {
				return nil, err
			}
			if job.ID != id {
				return nil, fmt.Errorf("plan preview %d was replaced by %d while the suite waited", id, job.ID)
			}
		}
		if job.State != "failed" || job.Error != planBusy {
			return &job, nil
		}
		if err := r.waitBusy(ctx, deadline, "plan", job.Error); err != nil {
			return nil, err
		}
	}
}

// waitBusy waits one poll interval for the instance's run in progress, or fails once the
// deadline has passed.
func (r *runner) waitBusy(ctx context.Context, deadline time.Time, what, why string) error {
	if time.Now().After(deadline) {
		return fmt.Errorf("the instance stayed busy for %s: %s", r.cfg.PlanTimeout, why)
	}
	r.logf("%s: %s; waiting", what, why)
	return sleep(ctx, r.cfg.Poll)
}

// state is what the suite read from the instance after the plan.
type state struct {
	settings     settingsBody
	series       []Series
	seriesErr    error
	details      map[int64]*SeriesDetail
	detailsErr   error
	library      Library
	libraryErr   error
	decisions    []Decision
	decisionsErr error
	groups       groupsBody
	gateCfg      gates.Config
	prefer       bool
	extraErr     error
	anilistCount int
	pages        map[string]int64
}

func (r *runner) load(ctx context.Context, plan *Plan) *state {
	st := &state{details: map[int64]*SeriesDetail{}}
	var errs []error
	errs = append(errs, r.api.get(ctx, "/api/settings", &st.settings))
	st.seriesErr = r.api.get(ctx, "/api/series", &st.series)
	st.libraryErr = r.api.get(ctx, "/api/library", &st.library)
	errs = append(errs, r.api.get(ctx, "/api/groups", &st.groups))
	var rules []ruleView
	errs = append(errs, r.api.get(ctx, "/api/rules", &rules))
	for _, rl := range rules {
		if rl.Enabled && rl.Action == "prefer" {
			st.prefer = true
		}
	}
	var g gatesBody
	errs = append(errs, r.api.get(ctx, "/api/gates", &g))
	st.gateCfg = g.Gates
	st.extraErr = errors.Join(errs...)

	want := map[int64]bool{}
	for _, s := range st.series {
		if s.Monitored {
			want[s.ID] = true
		}
	}
	if plan != nil {
		for _, p := range plan.Picks {
			want[p.SeriesID] = true
		}
		if plan.RunID != 0 {
			st.decisionsErr = r.api.get(ctx, "/api/debug/decisions?run="+strconv.FormatInt(plan.RunID, 10), &st.decisions)
		}
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var derrs []error
	for _, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			var d SeriesDetail
			err := r.api.get(ctx, "/api/series/"+strconv.FormatInt(id, 10), &d)
			mu.Lock()
			defer mu.Unlock()
			var ae *apiError
			switch {
			case err == nil:
				st.details[id] = &d
			case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			default:
				derrs = append(derrs, err)
			}
		}()
	}
	wg.Wait()
	st.detailsErr = errors.Join(derrs...)
	return st
}

func (st *state) presentTotal() int {
	n := 0
	for _, d := range st.details {
		n += len(d.present())
	}
	return n
}

func (st *state) baseline(instance, version string, now time.Time) *Baseline {
	b := &Baseline{Format: baselineFormat, At: now, Instance: instance, AppVersion: version,
		AniListCount: st.anilistCount, Series: []int64{}, Library: st.library, Attention: []int64{},
		Present: map[int64][]int{}, Pages: st.pages}
	for _, s := range st.series {
		if s.Monitored {
			b.Series = append(b.Series, s.ID)
			b.WantedTotal += s.WantedCount
		}
		if len(s.Attention) > 0 {
			b.Attention = append(b.Attention, s.ID)
		}
	}
	for id, d := range st.details {
		if p := d.present(); len(p) > 0 {
			b.Present[id] = p
			b.PresentTotal += len(p)
		}
	}
	return b
}

// canary runs the download canary with the self-generated test torrent: tracker-less, with
// no peers, so it can transfer nothing even if the client started it. Real picks stay out of
// the canary until they are proven to add stopped on every client version; the
// instance refuses them as well.
func (r *runner) canary(ctx context.Context, _ *Plan) (*CanaryResult, error) {
	return r.postCanary(ctx, map[string]any{"test_torrent": true})
}

// postCanary posts one canary, waiting while the instance refuses it because a run (or
// another canary) is in progress. Other refusals are returned.
func (r *runner) postCanary(ctx context.Context, body map[string]any) (*CanaryResult, error) {
	deadline := time.Now().Add(r.cfg.PlanTimeout)
	for {
		var res CanaryResult
		err := r.api.post(ctx, "/api/debug/canary", body, &res)
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusConflict &&
			(strings.HasPrefix(ae.Body, "a run is in progress") || strings.HasPrefix(ae.Body, "a canary is running")) {
			if err := r.waitBusy(ctx, deadline, "canary", ae.Body); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return &res, nil
	}
}

// snapshot reads the state the suite must leave as it was.
func (r *runner) snapshot(ctx context.Context) (snapshot, error) {
	var s snapshot
	var st struct {
		statusBody
		LastRuns []struct {
			ID int64 `json:"id"`
		} `json:"last_runs"`
	}
	var downloads []downloadView
	var approvals []approvalView
	var lib Library
	err := errors.Join(
		r.api.get(ctx, "/api/status", &st),
		r.api.get(ctx, "/api/downloads", &downloads),
		r.api.get(ctx, "/api/approvals?status=all", &approvals),
		r.api.get(ctx, "/api/library", &lib),
	)
	s.Mode, s.DryRun = st.Mode, st.DryRun
	for _, lr := range st.LastRuns {
		s.LastRun = max(s.LastRun, lr.ID)
	}
	for _, d := range downloads {
		s.Downloads = append(s.Downloads, fmt.Sprintf("%d %s %s", d.ID, strings.ToLower(d.InfoHash), d.State))
	}
	for _, a := range approvals {
		s.Approvals = append(s.Approvals, fmt.Sprintf("%d %s", a.ID, a.Status))
	}
	sort.Strings(s.Downloads)
	sort.Strings(s.Approvals)
	s.Library = fmt.Sprintf("%d files, %d present, %d unknown, %d unmapped", lib.Files, lib.Present, lib.Unknown, lib.UnmappedFolders)
	return s, err
}

// scanSummary is the summary of the orchestrator's scan step.
var scanSummary = regexp.MustCompile(`^(\d+) files, (\d+) present, (\d+) unknown, (\d+) unmapped folders`)

// libraryFromScan reads the library counts from a scan step's summary.
func libraryFromScan(summary string, attention int) (Library, bool) {
	m := scanSummary.FindStringSubmatch(summary)
	if m == nil {
		return Library{}, false
	}
	n := make([]int, 4)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	l := Library{Files: n[0], Present: n[1], Unknown: n[2], Ignored: n[0] - n[1] - n[2], UnmappedFolders: n[3],
		AttentionSeries: attention, IdentifiedRatio: 1}
	if k := l.Present + l.Unknown; k > 0 {
		l.IdentifiedRatio = float64(l.Present) / float64(k)
	}
	return l, true
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// AniListClient asks AniList for the list of the token's user.
type AniListClient struct {
	c *anilist.Client
}

// NewAniList returns an AniListSource for token; url and httpClient may be empty (production).
func NewAniList(url, token string, httpClient *http.Client) *AniListClient {
	return &AniListClient{c: anilist.New(anilist.Options{URL: url, HTTPClient: httpClient,
		Token: func(context.Context) (string, error) { return token, nil }})}
}

// List implements AniListSource.
func (a *AniListClient) List(ctx context.Context, statuses []string) (string, map[int64]string, error) {
	u, err := a.c.Viewer(ctx)
	if err != nil {
		return "", nil, err
	}
	es, err := a.c.FetchList(ctx, u.ID, statuses)
	if err != nil {
		return u.Name, nil, err
	}
	out := make(map[int64]string, len(es))
	for _, e := range es {
		out[e.Media.ID] = e.Status
	}
	return u.Name, out, nil
}

// Quick is the fast health probe behind "smoke --quick": GET /healthz, /api/status and
// /api/doctor, and nothing else. It returns nil when the instance answers all three and the
// doctor reports no failed check (warnings pass), else an error naming the failing endpoint.
func Quick(ctx context.Context, cfg Config) error {
	cfg.defaults()
	if cfg.BaseURL == "" {
		return errors.New("smoke: no instance URL")
	}
	a := &api{base: cfg.BaseURL, token: cfg.Token, http: cfg.HTTP}
	var h struct {
		Status string `json:"status"`
	}
	if err := a.get(ctx, "/healthz", &h); err != nil {
		return fmt.Errorf("healthz: %w", err)
	}
	if h.Status != "ok" {
		return fmt.Errorf("healthz: status %q, want \"ok\"", h.Status)
	}
	var st statusBody
	if err := a.get(ctx, "/api/status", &st); err != nil {
		return fmt.Errorf("status: %w", err)
	}
	var d doctorBody
	if err := a.get(ctx, "/api/doctor", &d); err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	if len(d.Results) == 0 {
		return errors.New("doctor: no results")
	}
	for _, r := range d.Results {
		if r.Status == "fail" {
			return fmt.Errorf("doctor: %s failed: %s", r.Name, r.Detail)
		}
	}
	if d.Failed {
		return errors.New("doctor: reported a failure but no failed check")
	}
	return nil
}
