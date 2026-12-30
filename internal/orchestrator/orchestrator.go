// SPDX-License-Identifier: GPL-3.0-or-later

// Package orchestrator runs the pipeline of docs/DESIGN.md §4.2 (sync AniList, scan the
// library, track downloads, compute the wanted episodes, plan the searches, dispatch the
// picks) and schedules it inside `serve` (§4.2.5).
//
// Every step is timed and recorded in the runs history. A step whose input is only
// refreshed (the AniList sync, the library scan, download tracking) degrades: its error is
// reported and the run goes on with what the database already holds. A step the rest
// depends on (catalog and rules, wanted, plan, dispatch) ends the run. Runs never
// overlap: Run is single-flight and a second caller gets ErrBusy.
//
// A dry run (config dry_run, on by default, or Options.DryRun) never contacts the download
// client, not even to list it: the wanted calculator takes the in-flight episodes from the
// downloads table, the dispatcher only records its decisions, and tracking is skipped. A
// fresh install with a placeholder qBittorrent password therefore never tries to log in.
//
// In mode "approve" the picks are queued instead of added (docs/DESIGN.md §4.2.9) and the
// client stays untouched while nothing approved is in flight: wanted takes the in-flight
// episodes from the downloads table, tracking is skipped, and the client is only taken from
// its provider once an approved download is being tracked.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/covers"
	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/franchise"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/watchsync"
)

// ErrBusy is returned by Run while another run is in progress.
var ErrBusy = errors.New("orchestrator: another run is in progress")

// ErrNoSeries is returned for a KindSeries run without Options.SeriesIDs.
var ErrNoSeries = errors.New("orchestrator: a series run needs the series to search")

// finishTimeout bounds the write of a run's result after its context ended.
const finishTimeout = 10 * time.Second

// Kind names a run in the runs history.
type Kind string

// Run kinds.
const (
	KindRun      Kind = "run"      // `run`: one full cycle
	KindPlan     Kind = "plan"     // `plan`: a full cycle as a dry run that keeps no search state
	KindSync     Kind = "sync"     // scheduled AniList sync
	KindFeeds    Kind = "feeds"    // scheduled feed polling
	KindBackfill Kind = "backfill" // scheduled targeted searches
	KindTrack    Kind = "track"    // scheduled download tracking
	KindScan     Kind = "scan"     // library scan only
	KindSeries   Kind = "series"   // targeted search for chosen series (Options.SeriesIDs), started by hand
)

// Options select the steps of a run.
type Options struct {
	Kind Kind
	// DryRun forces a dry run; the config's dry_run makes every run one.
	DryRun bool
	// Sync syncs the AniList list first.
	Sync bool
	// Scan scans the library; FullScan identifies every file again.
	Scan     bool
	FullScan bool
	// Track polls the download client (never in a dry run).
	Track bool
	// Search computes the wanted episodes, plans and dispatches.
	Search bool
	// Mode, ForceFeeds and IgnoreBackoff go into the planner request.
	Mode          planner.Mode
	ForceFeeds    bool
	IgnoreBackoff bool
	// Progress, when set, is called with each step as it finishes (from the run's goroutine).
	Progress func(Step)
	// SaveState stores the planner's backoff and feed poll time.
	SaveState bool
	// SeriesIDs are the series a KindSeries run searches (required there) and the series whose
	// folders a KindScan run scans instead of the whole library; other kinds ignore it.
	SeriesIDs []int64
}

// OptionsFor returns the steps of a run kind.
func OptionsFor(k Kind) Options {
	switch k {
	case KindRun:
		return Options{Kind: k, Sync: true, Scan: true, Track: true, Search: true, Mode: planner.ModeAll,
			ForceFeeds: true, SaveState: true}
	case KindPlan:
		return Options{Kind: k, DryRun: true, Sync: true, Scan: true, Search: true, Mode: planner.ModeAll,
			ForceFeeds: true}
	case KindSync:
		return Options{Kind: k, Sync: true}
	case KindFeeds:
		// The scheduler keeps the feed interval, so the planner's own stamp check is bypassed.
		return Options{Kind: k, Scan: true, Track: true, Search: true, Mode: planner.ModeFeeds,
			ForceFeeds: true, SaveState: true}
	case KindBackfill:
		return Options{Kind: k, Scan: true, Track: true, Search: true, Mode: planner.ModeBackfill, SaveState: true}
	case KindTrack:
		return Options{Kind: k, Track: true}
	case KindScan:
		return Options{Kind: k, Scan: true}
	case KindSeries:
		// Asked for now: the series is searched even when it is backed off.
		return Options{Kind: k, Scan: true, Track: true, Search: true, Mode: planner.ModeBackfill,
			IgnoreBackoff: true, SaveState: true}
	}
	return Options{Kind: k}
}

// Syncer syncs a list into the catalog (*listsync.Syncer); the statuses it syncs are its own.
type Syncer interface {
	Sync(ctx context.Context, st *store.Store) (listsync.Result, error)
	// Completed returns the catalog series that are COMPLETED on any list; it writes nothing.
	Completed(ctx context.Context, st *store.Store) ([]int64, error)
}

// Deps are the collaborators of an Orchestrator.
type Deps struct {
	Store *store.Store
	// List may be nil: the sync step is then skipped.
	List Syncer
	// Source is searched by the planner.
	Source source.Source
	// Fallback is asked by the planner when Source fails or finds nothing (optional).
	Fallback source.Source
	// Airing are the sources whose latest feed the planner polls first in airing mode
	// (SubsPlease); optional.
	Airing []source.Source
	// Indexers are the searching sources of the `[[sources]]` tables (Torznab): the planner asks
	// them for what the primary and fallback sources leave uncovered, within each one's share.
	Indexers []source.Source
	// Client is the download client; it is never called in a dry run. When it is a
	// client.Provider, each run takes the client it uses from it at the start.
	Client client.DownloadClient
	// Relations is loaded (refreshed when stale) by the first run and after each sync; nil
	// uses the embedded anime-relations snapshot.
	Relations *relations.Manager
	// MediaServers are asked to rescan their libraries when downloads completed.
	MediaServers []mediaserver.Server
	// Notify receives events about the run; nil sends none. Emitting never blocks.
	Notify *notify.Manager
	// TokenExpiry reports when the AniList token expires, checked after each sync; nil or
	// ok=false skips the check.
	TokenExpiry func(ctx context.Context) (t time.Time, ok bool)
	// FetchMedia fetches AniList media by id for the prequel chain outside the catalog; nil skips it.
	FetchMedia func(ctx context.Context, ids []int64) ([]anilist.Media, error)
	// AddLibrary stores an AniList entry as a library-only series (unmonitored, no list write);
	// the library scan adds the entries its unknown files suggest. nil skips the step.
	AddLibrary func(ctx context.Context, anilistID int64) (added bool, title string, err error)
	// HTTP fetches the cover images; nil uses a default client.
	HTTP *http.Client
	Log  *slog.Logger
	Now  func() time.Time
}

// Orchestrator runs the pipeline. It keeps the recognition engine and the library scanner
// between runs; the engine is reloaded from the store at the start of every run, so
// edits made by other processes (aliases, pins, a sync) are picked up.
type Orchestrator struct {
	cfg *config.Config
	d   Deps

	mu          sync.Mutex   // single flight
	engMu       sync.RWMutex // guards the eng pointer for Reload while a run may create it
	eng         *recognition.Engine
	scanner     *library.Scanner
	scannerRoot string // the library_root the scanner was built for
	relsLoaded  bool
}

// New returns an Orchestrator.
func New(cfg *config.Config, d Deps) *Orchestrator {
	if d.Log == nil {
		d.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Orchestrator{cfg: cfg, d: d}
}

// Run runs the steps selected by opts and records the run. It returns ErrBusy (and no
// result) when another run is in progress. Otherwise the result is always returned, also
// with the error that ended the run early.
func (o *Orchestrator) Run(ctx context.Context, opts Options) (res *Result, err error) {
	if !o.mu.TryLock() {
		return nil, ErrBusy
	}
	defer o.mu.Unlock()
	// A panic outside the steps (those are recovered in runner.run, which records the run
	// as failed) must not take the process down either.
	defer func() {
		if p := recover(); p != nil {
			err = o.panicError(p)
			if res == nil {
				res = &Result{Kind: opts.Kind, Err: err}
			}
		}
	}()
	if opts.Kind == "" {
		opts.Kind = KindRun
	}
	if opts.Kind == KindSeries && len(opts.SeriesIDs) == 0 {
		return &Result{Kind: opts.Kind, Err: ErrNoSeries}, ErrNoSeries
	}
	// Settings change while the service runs: every run reads the stored ones again.
	// A cancelled caller context must not make the stored settings look broken.
	cfg, err := settings.Effective(context.WithoutCancel(ctx), o.d.Store, o.cfg)
	if err != nil {
		o.d.Log.Warn("ignoring a stored setting", "err", err)
	}
	r := &runner{o: o, opts: opts, cfg: cfg, dry: cfg.DryRun() || opts.DryRun}
	r.queue = !r.dry && cfg.EffectiveMode() == config.ModeApprove
	r.res = &Result{Kind: opts.Kind, DryRun: r.dry, Queue: r.queue, Started: o.d.Now()}
	// Credentials changed in the web UI apply from here on: the notification channels are
	// rebuilt when they changed, and the run keeps one download client from start to end.
	if err := o.d.Notify.Refresh(ctx); err != nil {
		o.d.Log.Warn("notification channels", "err", err)
	}
	if !r.dry && !r.queue {
		r.attachClient(ctx)
	}
	return r.run(ctx)
}

// attachClient takes the run's download client; when it is a client.Provider this resolves
// the current one.
func (r *runner) attachClient(ctx context.Context) {
	r.cl = r.o.d.Client
	if p, ok := r.cl.(client.Provider); ok {
		if cl, err := p.Current(ctx); err == nil {
			r.cl = cl
		} // otherwise every call fails with the reason, reported by the step that made it
	}
}

// Close delivers the queued notifications, waiting at most timeout. Call it once when
// the orchestrator is no longer used.
func (o *Orchestrator) Close(timeout time.Duration) { o.d.Notify.Close(timeout) }

// Notifier returns the notification manager (nil when none is configured).
func (o *Orchestrator) Notifier() *notify.Manager { return o.d.Notify }

// Busy reports whether a run is in progress.
func (o *Orchestrator) Busy() bool {
	if !o.mu.TryLock() {
		return true
	}
	o.mu.Unlock()
	return false
}

// Reload brings the recognition engine up to date with the store (aliases, pins, ignore
// patterns, catalog) without waiting for the next run. Before the first run there is no
// engine yet and the run loads everything anyway. The engine is safe for concurrent use,
// so a reload may overlap a run.
func (o *Orchestrator) Reload(ctx context.Context) error {
	o.engMu.RLock()
	eng := o.eng
	o.engMu.RUnlock()
	if eng == nil {
		return nil
	}
	return (&recognition.Editor{Store: o.d.Store, Engine: eng}).Reload(ctx)
}

// runner is the state of one Run.
type runner struct {
	o    *Orchestrator
	opts Options
	cfg  *config.Config // the config file with the settings changed in the UI
	dry  bool
	// queue is mode "approve": picks are queued, and the client is not touched until an
	// approved download is in flight.
	queue bool
	res   *Result
	rules *rules.Engine
	disp  *dispatch.Dispatcher
	// cl is the download client of this run; nil in a dry run.
	cl client.DownloadClient
	// unknown are the files the last scan could not place (for a notification).
	unknown []store.LocalFile
	// problems are the library problems found by the scan (removals held back).
	problems []library.Problem
	// scanned is set when the scan step completed.
	scanned bool
}

func (r *runner) run(ctx context.Context) (*Result, error) {
	st, res := r.o.d.Store, r.res
	// Tracking runs every minute; it only leaves a row when something happened.
	quiet := r.opts.Kind == KindTrack
	if !quiet {
		id, err := st.StartRun(ctx, string(r.opts.Kind), r.dry, res.Started)
		if err != nil {
			return res, err
		}
		res.RunID = id
	}
	err := r.safeSteps(ctx)
	res.Finished = r.o.d.Now()
	r.notify(ctx)
	res.Err = err
	if quiet && err == nil && !res.eventful() {
		return res, nil
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	if quiet {
		id, serr := st.StartRun(wctx, string(r.opts.Kind), r.dry, res.Started)
		if serr != nil {
			return res, errors.Join(err, serr)
		}
		res.RunID = id
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if ferr := st.FinishRun(wctx, res.RunID, res.Finished, res.Stats, msg); ferr != nil {
		return res, errors.Join(err, ferr)
	}
	return res, err
}

// panicError logs a recovered panic with its stack and turns it into an error.
func (o *Orchestrator) panicError(p any) error {
	o.d.Log.Error("run panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
	return fmt.Errorf("run panicked: %v", p)
}

// safeSteps runs steps; a panic ends the run with an error, so it is recorded as failed.
func (r *runner) safeSteps(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = r.o.panicError(p)
		}
	}()
	return r.steps(ctx)
}

// steps runs the pipeline. Degrading steps record their error and let it go on.
func (r *runner) steps(ctx context.Context) error {
	if r.queue && (r.opts.Track || r.opts.Search) {
		active, err := r.inFlight(ctx)
		if err != nil {
			return err
		}
		if active {
			r.attachClient(ctx)
		}
	}
	if r.opts.Sync {
		r.degrade(ctx, "sync", r.sync)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	scan := r.opts.Scan
	if !scan && r.res.Sync != nil && r.res.Sync.Added > 0 {
		scan = true
	}
	if scan || r.opts.Search {
		if err := r.must(ctx, "catalog", r.catalog); err != nil {
			return err
		}
	}
	if !scan && r.opts.Search {
		// Never work out what is wanted from an inventory that predates the catalog: every
		// episode of a series the last scan could not place would look missing.
		if _, stale, err := library.ScanStale(ctx, r.o.d.Store); err != nil {
			return fmt.Errorf("library scan state: %w", err)
		} else if stale {
			scan = true
		}
	}
	if scan {
		r.degrade(ctx, "scan", r.scan)
		if err := ctx.Err(); err != nil {
			return err
		}
		if !r.scanned && r.opts.Search {
			if _, stale, err := library.ScanStale(ctx, r.o.d.Store); err == nil && stale {
				return errors.New("scan: the library scan failed and the stored inventory predates the catalog; " +
					"refusing to work out the wanted episodes from it")
			}
		}
	}
	if r.opts.Track {
		switch {
		case r.dry:
			r.skip("track", "dry run: the download client is not contacted")
		case r.queue && r.cl == nil:
			r.skip("track", "approve mode: nothing approved is in flight, the download client is not contacted")
		default:
			if r.o.eng == nil { // a tracking-only run rescans finished series
				if err := r.must(ctx, "catalog", r.catalog); err != nil {
					return err
				}
			}
			r.degrade(ctx, "track", r.track)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
	if !r.opts.Search {
		return nil
	}
	var want []wanted.Result
	if err := r.must(ctx, "wanted", func(ctx context.Context) (string, error) {
		var err error
		want, err = r.wanted(ctx)
		return r.wantedSummary(), err
	}); err != nil {
		return err
	}
	if !r.dry && r.hasScheduleSource() {
		r.degrade(ctx, "schedule", r.bindSchedule)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if err := r.must(ctx, "plan", func(ctx context.Context) (string, error) {
		return r.plan(ctx, want)
	}); err != nil {
		return err
	}
	return r.must(ctx, "dispatch", r.dispatch)
}

// inFlight reports whether a download we added is queued, downloading or stalled.
func (r *runner) inFlight(ctx context.Context) (bool, error) {
	ds, err := r.o.d.Store.ListDownloads(ctx)
	if err != nil {
		return false, err
	}
	for _, d := range ds {
		switch d.State {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
			return true, nil
		default:
			// Finished downloads are not in flight.
		}
	}
	return false, nil
}

// must runs a step the rest of the run depends on; its error ends the run.
func (r *runner) must(ctx context.Context, name string, fn func(context.Context) (string, error)) error {
	return r.step(ctx, name, true, fn)
}

// degrade runs a step whose failure leaves the stored data in place; the run goes on.
func (r *runner) degrade(ctx context.Context, name string, fn func(context.Context) (string, error)) {
	_ = r.step(ctx, name, false, fn)
}

// step runs fn as the named step and records it. A fatal step's error (or any error once
// ctx has ended) is returned; a degrading step's error is recorded as degraded.
func (r *runner) step(ctx context.Context, name string, fatal bool, fn func(context.Context) (string, error)) error {
	start := time.Now()
	summary, err := fn(ctx)
	s := Step{Name: name, Duration: time.Since(start), Summary: summary, Status: StatusOK}
	log := r.o.d.Log.With("run", r.res.RunID, "kind", r.opts.Kind, "step", name, "took", s.Duration.Round(time.Millisecond))
	switch {
	case err == nil:
		log.Info("step done", "summary", summary)
	case fatal || ctx.Err() != nil:
		s.Status, s.Error = StatusFailed, err.Error()
		log.Error("step failed, run stopped", "err", err)
	default:
		s.Status, s.Error = StatusDegraded, err.Error()
		log.Warn("step failed, continuing with stored data", "err", err)
		err = nil
	}
	r.res.Stats.Steps = append(r.res.Stats.Steps, s)
	if r.opts.Progress != nil {
		r.opts.Progress(s)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (r *runner) skip(name, why string) {
	r.res.Stats.Steps = append(r.res.Stats.Steps, Step{Name: name, Status: StatusSkipped, Summary: why})
}

func (r *runner) sync(ctx context.Context) (string, error) {
	if r.o.d.List == nil {
		return "", errors.New("no list configured; using the stored catalog")
	}
	sr, err := r.o.d.List.Sync(ctx, r.o.d.Store)
	if err != nil {
		return "using the stored catalog", err
	}
	r.res.Sync = &sr
	if err := r.o.d.Store.MarkMonitoredTracked(ctx); err != nil { // what the archive may move
		r.o.d.Log.Warn("mark tracked series failed", "err", err)
	}
	if ls, ok := r.o.d.List.(*listsync.Syncer); ok && len(r.o.d.MediaServers) > 0 { // dry run logs only
		wr, err := watchsync.Sync(ctx, watchsync.Deps{Store: r.o.d.Store, Servers: r.o.d.MediaServers, Lists: ls,
			LibraryRoot: r.cfg.LibraryRoot, DryRun: r.dry, Log: r.o.d.Log, Now: r.o.d.Now})
		switch {
		case err != nil:
			r.o.d.Log.Warn("jellyfin-sync: skipped", "err", err)
		case wr.Ran: // one line per run, also when nothing was raised
			r.o.d.Log.Info("jellyfin-sync: " + wr.String())
		}
	}
	if r.o.cfg.DataDir != "" { // covers are not downloads: fetched in dry run too
		if _, err := covers.Fetch(ctx, r.o.d.Store, r.o.d.HTTP, filepath.Join(r.o.cfg.DataDir, "covers")); err != nil {
			r.o.d.Log.Warn("covers: fetch failed", "err", err)
		}
		// Covers of season entries are kept 30 days after their download.
		if _, err := covers.PruneAniList(covers.AniListDir(filepath.Join(r.o.cfg.DataDir, "covers")), 30*24*time.Hour, r.o.d.Now()); err != nil {
			r.o.d.Log.Warn("covers: prune anilist failed", "err", err)
		}
	}
	if r.o.d.FetchMedia != nil { // not a download: runs in dry run too
		if _, err := franchise.Resolve(ctx, r.o.d.Store, r.o.d.FetchMedia); err != nil {
			r.o.d.Log.Warn("franchise: resolve failed", "err", err)
		}
	}
	if sr.MappingWarning != "" {
		o := r.o
		o.d.Log.Warn("offline mapping database refresh failed, using the cached or embedded copy", "err", sr.MappingWarning)
	}
	r.res.Stats.SeriesAdded, r.res.Stats.SeriesUpdated, r.res.Stats.SeriesUnmonitored = sr.Added, sr.Updated, sr.Unmonitored
	r.o.relsLoaded = false // refresh anime-relations with the catalog
	if _, err := layout.Derive(ctx, r.o.d.Store); err != nil {
		r.o.d.Log.Warn("show mapping derivation failed", "err", err)
	}
	sum := sr.String()
	if n := r.archive(ctx); n > 0 {
		r.res.Stats.Archived = n
		sum += fmt.Sprintf(", archived %d", n)
	}
	return sum, nil
}

// catalog (re)loads anime-relations, the recognition engine and the rules.
func (r *runner) catalog(ctx context.Context) (string, error) {
	o, st := r.o, r.o.d.Store
	if !o.relsLoaded && o.d.Relations != nil {
		if err := o.d.Relations.Load(ctx); err != nil {
			// Load installs the cached or embedded copy anyway.
			r.res.Stats.Errors = append(r.res.Stats.Errors, err.Error())
			o.d.Log.Warn("anime-relations refresh failed, using the cached or embedded copy", "err", err)
		}
	}
	o.relsLoaded = true
	if o.eng == nil {
		var redirect recognition.Redirector
		if o.d.Relations != nil {
			redirect = o.d.Relations
		} else if t, err := relations.Embedded(); err == nil {
			redirect = t
		}
		eng := recognition.NewEngine(recognition.Options{Relations: redirect})
		o.engMu.Lock()
		o.eng = eng
		o.engMu.Unlock()
	}
	if o.scanner == nil || o.scannerRoot != r.cfg.LibraryRoot {
		// The library folder may be chosen in the web UI while the service runs.
		o.scannerRoot = r.cfg.LibraryRoot
		o.scanner = library.New(st, o.eng, library.Options{Root: r.cfg.LibraryRoot,
			VideoExtensions: config.VideoExtensions(), Now: o.d.Now})
	}
	ed := recognition.Editor{Store: st, Engine: o.eng}
	if err := ed.Reload(ctx); err != nil {
		return "", err
	}
	if _, err := rules.Seed(ctx, st, o.cfg.Preferences); err != nil {
		return "", err
	}
	eng, err := rules.Load(ctx, st, o.cfg.Preferences)
	if err != nil {
		return "", err
	}
	r.rules = eng
	series, err := st.ListSeries(ctx)
	if err != nil {
		return "", err
	}
	monitored := 0
	for _, s := range series {
		if s.Monitored {
			monitored++
		}
	}
	return fmt.Sprintf("%d series (%d monitored)", len(series), monitored), nil
}

// scan scans the library. A root that is unreadable, or empty while files are on record, is
// refused by the scanner (a missing mount: scanning it would mark every episode removed), and
// so are removals that look like one (library.Problem). Those are reported as problems of the
// run and notified.
func (r *runner) scan(ctx context.Context) (string, error) {
	if _, err := os.ReadDir(r.cfg.LibraryRoot); err != nil {
		return "using the stored inventory", fmt.Errorf("library root: %w", err)
	}
	if r.opts.Kind == KindScan && len(r.opts.SeriesIDs) > 0 {
		return r.scanSeries(ctx)
	}
	rep, err := r.o.scanner.Scan(ctx, r.opts.FullScan)
	r.libraryProblems(ctx)
	if err != nil {
		return "using the stored inventory", err
	}
	r.scanned = true
	extra := ""
	if ids := libraryCandidates(rep.Unknown()); len(ids) > 0 && r.o.d.AddLibrary != nil {
		if r.dry {
			extra = fmt.Sprintf(", would add %d library-only series", len(ids))
		} else if titles := r.addLibrary(ctx, ids); len(titles) > 0 {
			extra = fmt.Sprintf(", added %d library-only series (%s)", len(titles), strings.Join(titles, ", "))
			if _, err := r.catalog(ctx); err != nil {
				return "using the stored inventory", err
			}
			r.res.Stats.LedgerChanges += len(rep.Ledger)            // the re-scan's report replaces this one
			if rep, err = r.o.scanner.Scan(ctx, true); err != nil { // once, never in a loop
				r.libraryProblems(ctx)
				return "using the stored inventory", err
			}
		}
	}
	r.inferGroupLocks(ctx)
	s := &r.res.Stats
	s.LedgerChanges += len(rep.Ledger)
	r.unknown = rep.Unknown()
	s.FilesScanned, s.FilesPresent, s.FilesUnknown = len(rep.Files), len(rep.Present()), len(r.unknown)
	sum := fmt.Sprintf("%d files, %d present, %d unknown, %d unmapped folders",
		s.FilesScanned, s.FilesPresent, s.FilesUnknown, unmapped(rep))
	if n := len(rep.Attention); n > 0 {
		sum += fmt.Sprintf(", %d series need attention", n)
	}
	return sum + extra, nil
}

// maxLibraryAdds caps the entries one scan adds library-only.
const maxLibraryAdds = 5

// libraryCandidates are the AniList IDs of the entries outside the catalog (a negative
// suggestion) that unknown files in a mapped folder (FolderSeriesID set) point at: distinct,
// sorted, at most maxLibraryAdds.
func libraryCandidates(unknown []store.LocalFile) []int64 {
	var ids []int64
	for _, f := range unknown {
		if f.Suggestion != nil && *f.Suggestion < 0 && f.FolderSeriesID != nil {
			ids = append(ids, -*f.Suggestion)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > maxLibraryAdds {
		ids = ids[:maxLibraryAdds]
	}
	return ids
}

// addLibrary adds each entry library-only and returns the titles of those newly added. An
// error is logged and the next ID is tried.
func (r *runner) addLibrary(ctx context.Context, ids []int64) []string {
	var titles []string
	for _, id := range ids {
		added, title, err := r.o.d.AddLibrary(ctx, id)
		if err != nil {
			r.o.d.Log.Warn("library scan: adding a library-only series failed", "anilist_id", id, "err", err)
			continue
		}
		if added {
			if title == "" {
				title = fmt.Sprintf("AniList %d", id)
			}
			titles = append(titles, title)
		}
	}
	return titles
}

// scanSeries scans only the folders of the run's series (a KindScan run with SeriesIDs, the
// series page's button), one ScanSeries per series; the rest of the library is left alone.
// The root guard and problem handling are those of scan.
func (r *runner) scanSeries(ctx context.Context) (string, error) {
	s := &r.res.Stats
	for _, id := range r.opts.SeriesIDs {
		rep, err := r.o.scanner.ScanSeries(ctx, id, r.opts.FullScan)
		if err != nil {
			r.libraryProblems(ctx)
			return "using the stored inventory", err
		}
		s.LedgerChanges += len(rep.Ledger)
		s.FilesScanned += len(rep.Files)
		s.FilesPresent += len(rep.Present())
		s.FilesUnknown += len(rep.Unknown())
	}
	r.libraryProblems(ctx)
	r.inferGroupLocks(ctx)
	return fmt.Sprintf("%d files, %d present, %d unknown", s.FilesScanned, s.FilesPresent, s.FilesUnknown), nil
}

// libraryProblems reads the problems the scan recorded into the run's stats; notify announces them.
func (r *runner) libraryProblems(ctx context.Context) {
	ps, err := library.LoadProblems(ctx, r.o.d.Store)
	if err != nil {
		r.o.d.Log.Warn("library problems", "err", err)
		return
	}
	r.problems = ps
	r.res.Stats.LibraryProblems = len(ps)
	for _, p := range ps {
		r.res.Stats.Errors = append(r.res.Stats.Errors, "library: "+p.Message)
	}
}

func unmapped(rep *library.Report) int {
	n := 0
	for _, f := range rep.Folders {
		if f.SeriesID == nil {
			n++
		}
	}
	return n
}

// dispatcher returns the run's dispatcher; in a dry run it has no client.
func (r *runner) dispatcher() *dispatch.Dispatcher {
	if r.disp == nil {
		opts := dispatch.OptionsFrom(r.cfg)
		opts.DryRun, opts.Queue, opts.Log, opts.Now = r.dry, r.queue, r.o.d.Log, r.o.d.Now
		opts.Space = diskguard.New(r.cfg, r.o.d.Store, r.o.d.Notify)
		var rescan dispatch.Rescanner
		if r.o.scanner != nil {
			rescan = r.o.scanner
		}
		r.disp = dispatch.New(r.o.d.Store, r.client(), rescan, opts)
	}
	return r.disp
}

// client is the download client, nil in a dry run and in approve mode while nothing approved
// is in flight.
func (r *runner) client() client.DownloadClient {
	if r.dry || r.cl == nil {
		return nil
	}
	return r.cl
}

func (r *runner) track(ctx context.Context) (string, error) {
	if r.client() == nil {
		return "", errors.New("no download client configured")
	}
	rep, err := r.dispatcher().Track(ctx)
	if err != nil {
		return "", err
	}
	r.res.Track = rep
	s := &r.res.Stats
	s.LedgerChanges += len(rep.Ledger)
	s.TrackAdopted, s.Completed, s.Stalled = len(rep.Adopted), len(rep.Completed), len(rep.Stalled)
	s.Failed, s.Vanished = len(rep.Failed), len(rep.Vanished)
	s.Upgraded, s.UpgradesFailed = len(rep.Upgraded), len(rep.UpgradeFailed)
	for _, e := range rep.Errors {
		s.Errors = append(s.Errors, "track: "+e.Error())
	}
	sum := fmt.Sprintf("%d completed, %d stalled and removed, %d failed, %d vanished, %d adopted",
		s.Completed, s.Stalled, s.Failed, s.Vanished, s.TrackAdopted)
	if s.Upgraded+s.UpgradesFailed > 0 {
		sum += fmt.Sprintf(", %d upgraded, %d upgrades not done", s.Upgraded, s.UpgradesFailed)
	}
	if len(rep.Completed)+len(rep.Upgraded) > 0 && len(r.o.d.MediaServers) > 0 { // an upgrade swaps a file too
		// A media server that cannot be reached is no reason to fail the run: it rescans on
		// its own schedule anyway.
		if err := mediaserver.Refresh(ctx, r.o.d.MediaServers); err != nil {
			r.o.d.Log.Warn("media server refresh failed", "err", err)
			sum += "; media server refresh failed: " + err.Error()
		} else {
			sum += "; media servers asked to rescan"
		}
	}
	return sum, nil
}

// wanted computes the series with wanted episodes. In a dry run the client is not listed
// and in-flight episodes come from the downloads table alone; otherwise a failing listing
// ends the run rather than risking duplicate downloads.
//
// The episode ledger is reconciled first, so it reflects the list progress just synced and
// downloads that finished while no scan ran.
func (r *runner) wanted(ctx context.Context) ([]wanted.Result, error) {
	n, err := r.o.d.Store.ExpireApprovals(ctx, r.o.d.Now())
	if err != nil {
		return nil, fmt.Errorf("approval queue: %w", err)
	}
	r.res.Stats.ApprovalsExpired = n
	ts, err := ledger.Reconcile(ctx, r.o.d.Store, r.o.d.Now())
	if err != nil {
		return nil, fmt.Errorf("episode ledger: %w", err)
	}
	r.res.Stats.LedgerChanges += len(ts)
	calc := wanted.New(r.o.d.Store, r.client())
	calc.SetNow(r.o.d.Now)
	calc.SetGates(r.cfg.Gates)
	all, err := calc.All(ctx)
	if err != nil {
		return nil, err
	}
	var out []wanted.Result
	for _, w := range all {
		if r.opts.Kind == KindSeries && !slices.Contains(r.opts.SeriesIDs, w.SeriesID) {
			continue // a search for chosen series plans and counts only those
		}
		if len(w.Attention) > 0 {
			r.res.Stats.SeriesAttention++
		}
		held := len(w.Gated())
		r.res.Stats.EpisodesHeld += held
		if len(w.Wanted) > 0 || len(w.Attention) > 0 || held > 0 {
			out = append(out, w) // the planner reports the ones that need attention or are held back
		}
		if len(w.Wanted) > 0 {
			r.res.Stats.SeriesWanted++
			r.res.Stats.EpisodesWanted += len(w.Wanted)
		}
	}
	return out, nil
}

func (r *runner) wantedSummary() string {
	s := fmt.Sprintf("%d episodes of %d series", r.res.Stats.EpisodesWanted, r.res.Stats.SeriesWanted)
	if n := r.res.Stats.EpisodesHeld; n > 0 {
		s += fmt.Sprintf(", %d held back by gates", n)
	}
	if n := r.res.Stats.SeriesAttention; n > 0 {
		s += fmt.Sprintf(", %d series need attention and are not planned", n)
	}
	if r.dry || r.queue {
		s += " (episodes already downloading not counted; "
		if r.dry {
			s += "dry run)"
		} else {
			s += "approve mode)"
		}
	}
	return s
}

func (r *runner) plan(ctx context.Context, want []wanted.Result) (string, error) {
	if r.o.d.Source == nil {
		return "", errors.New("no release source configured")
	}
	opts := planner.OptionsFrom(r.cfg)
	opts.Now = r.o.d.Now
	global, err := wanted.GlobalGates(ctx, r.o.d.Store, r.cfg.Gates)
	if err != nil {
		return "", err
	}
	opts.RunCaps = global.RunCaps
	if r.o.cfg.AnimeTosho.Enabled {
		opts.Fallback = r.o.d.Fallback
	}
	opts.Airing = r.o.d.Airing
	opts.Indexers = r.o.d.Indexers
	_, opts.SelectFiles = client.SelectorOf(r.o.d.Client)
	pl := planner.New(r.o.d.Store, r.o.d.Source, r.o.eng, r.rules, opts)
	plan, err := pl.Plan(ctx, planner.Request{Wanted: want, Mode: r.opts.Mode,
		ForceFeeds: r.opts.ForceFeeds, IgnoreBackoff: r.opts.IgnoreBackoff})
	if err != nil {
		return "", err
	}
	r.res.Plan = plan
	s := &r.res.Stats
	s.Queries = len(plan.Queries)
	for _, q := range plan.Queries {
		s.ReleasesSeen += q.Results
	}
	s.Candidates = len(plan.Decisions(0))
	s.Picks, s.Unresolved = len(plan.Picks), len(plan.Unresolved)
	for _, h := range plan.Held {
		if h.Gate == gates.RunCaps {
			s.PicksCapped++
		}
	}
	for _, e := range plan.Errors {
		s.Errors = append(s.Errors, "plan: "+e)
	}
	if r.opts.SaveState {
		if err := pl.Save(ctx, plan); err != nil {
			return "", err
		}
	}
	sum := fmt.Sprintf("%d picks, %d series unresolved, %d of %d queries, %d releases seen, %d candidates",
		s.Picks, s.Unresolved, s.Queries, plan.Budget, s.ReleasesSeen, s.Candidates)
	if s.PicksCapped > 0 {
		sum += fmt.Sprintf(", %d picks held back by the run caps", s.PicksCapped)
	}
	return sum, nil
}

func (r *runner) dispatch(ctx context.Context) (string, error) {
	// The free-space guard announces a crossing once; a failed measurement only logs (Dispatch decides).
	if _, err := diskguard.New(r.cfg, r.o.d.Store, r.o.d.Notify).Observe(ctx); err != nil && r.o.d.Log != nil {
		r.o.d.Log.Warn("free space guard", "err", err)
	}
	rep, err := r.dispatcher().Dispatch(ctx, r.res.RunID, r.res.Plan)
	if rep != nil {
		r.res.Dispatch = rep
		s := &r.res.Stats
		s.LedgerChanges += len(rep.Ledger)
		s.Added, s.Adopted = rep.Count(dispatch.ActionAdded), rep.Count(dispatch.ActionAdopted)
		s.WouldAdd, s.DispatchFailed = rep.Count(dispatch.ActionWouldAdd), rep.Count(dispatch.ActionFailed)
		s.Queued = rep.Count(dispatch.ActionQueued)
		for _, e := range rep.Entries {
			if e.Err != nil {
				s.Errors = append(s.Errors, fmt.Sprintf("dispatch %s: %v", e.Pick.Release.Title, e.Err))
			}
		}
	}
	if err != nil {
		return "", err
	}
	s := r.res.Stats
	if rep != nil && rep.Paused != "" {
		return fmt.Sprintf("paused, nothing added or queued: %s", rep.Paused), nil
	}
	if r.dry {
		return fmt.Sprintf("dry run: would add %d", s.WouldAdd), nil
	}
	if r.queue {
		pending, err := r.o.d.Store.CountPendingApprovals(ctx)
		if err != nil {
			return "", err
		}
		r.res.Stats.ApprovalsPending = pending
		return fmt.Sprintf("approve mode: %d queued for approval, %d pending in all, %d already tracked, %d failed",
			s.Queued, pending, rep.Count(dispatch.ActionSkipped), s.DispatchFailed), nil
	}
	return fmt.Sprintf("%d added, %d adopted, %d already tracked, %d failed",
		s.Added, s.Adopted, rep.Count(dispatch.ActionSkipped), s.DispatchFailed), nil
}

func (r *runner) hasScheduleSource() bool {
	for _, s := range r.o.d.Airing {
		if _, ok := s.(scheduleSource); ok {
			return r.o.eng != nil
		}
	}
	return false
}
