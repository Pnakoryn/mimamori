// SPDX-License-Identifier: GPL-3.0-or-later

// Package planner decides what to ask the release source for and which releases cover the
// wanted episodes (docs/DESIGN.md §4.2 steps 4–6, §4.2.3).
//
// One planning run works in three stages:
//
//   - Known releases: releases a source reported recently that were identified as one of
//     the series with wanted episodes are candidates again, without a request.
//   - Airing mode: every FeedInterval the uploader feeds of the preferred groups and one
//     category feed are polled. One request covers every show those uploaders release.
//   - Backfill mode: series whose wanted episodes are still not covered get targeted
//     queries built from their best titles, refined with "batch" and group names when the
//     source's answer was cut off. A series whose search finds nothing usable is backed off
//     exponentially (BackoffBase doubling up to BackoffMax).
//
// Every request counts against QueryBudget, so a run never sends more than that. Apart
// from those, a run fetches at most maxTorrentFetches .torrent files, to read the episodes
// of releases whose name does not give them (filelist.go).
//
// Candidates are filtered and ranked by the rules engine; the planner then picks, per
// series, a set of releases that covers as many wanted episodes as possible without two
// downloads for the same episode: batches first when the series is finished and a batch
// covers enough of the wanted episodes, then singles, then batches that fill gaps no
// single release covers.
package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/upgrade"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// Store is the part of *store.Store the planner uses.
type Store interface {
	ListSeries(ctx context.Context) ([]store.Series, error)
	GetSeries(ctx context.Context, id int64) (store.Series, error)
	ListTitles(ctx context.Context, seriesID int64) ([]store.SeriesTitle, error)
	ListEpisodeStates(ctx context.Context, seriesIDs ...int64) ([]store.EpisodeRecord, error)
	ListEpisodeHistory(ctx context.Context, seriesID int64, episode, limit int) ([]store.EpisodeEvent, error)
	ListSeriesQueries(ctx context.Context, seriesID int64) ([]string, error)
	ListDownloads(ctx context.Context) ([]store.Download, error)
	CountDownloadsSince(ctx context.Context, t time.Time) (int, error)
	ListSearchStates(ctx context.Context) (map[int64]store.SearchState, error)
	SaveSearchState(ctx context.Context, st store.SearchState) error
	ListRecentReleases(ctx context.Context, seriesIDs []int64, since time.Time) ([]store.Release, error)
	SetReleaseMatch(ctx context.Context, infoHash string, m store.ReleaseMatch) error
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// For quality upgrades (Options.Upgrades), only asked when they are on.
	ListLocalFiles(ctx context.Context) ([]store.LocalFile, error)
	ListEpisodeKeeps(ctx context.Context) (map[int64]map[int]store.EpisodeKeep, error)
	ListUpgrades(ctx context.Context, seriesIDs ...int64) ([]store.Upgrade, error)
	// For replacements the user asked for.
	ListReplacements(ctx context.Context, seriesIDs ...int64) ([]store.Replacement, error)
}

// Defaults for zero Options fields.
const (
	DefaultFeedInterval     = 15 * time.Minute
	DefaultCategory         = "1_2"
	DefaultQueryBudget      = 20
	DefaultQueriesPerSeries = 4
	DefaultBatchMinCoverage = 0.7
	DefaultBackoffBase      = 6 * time.Hour
	DefaultBackoffMax       = 72 * time.Hour
	// DefaultResultCap is how many items nyaa's RSS returns at most; an answer that long
	// was probably cut off.
	DefaultResultCap = 75
	// DefaultIndexerShare is how many requests per run an indexer gets unless it says otherwise.
	DefaultIndexerShare = 10
	// DefaultKnownAge is how long a release seen before stays a candidate without being
	// seen again.
	DefaultKnownAge = 72 * time.Hour
	// DefaultManualQueries is how many query texts a manual search sends to each source.
	DefaultManualQueries = 6
)

// feedStampKey is the kv_cache key holding the unix time of the last feed poll.
const feedStampKey = "planner:feeds_polled_at"

// Options configure a Planner. Zero values pick the defaults.
type Options struct {
	FeedInterval time.Duration
	// Category and Filter go into every query (nyaa c= and f=).
	Category string
	Filter   int
	// QueryBudget caps the source requests of one run.
	QueryBudget int
	// QueriesPerSeries caps the backfill queries for one series in one run.
	QueriesPerSeries int
	// BatchMinCoverage is the share of the wanted episodes a batch must cover, and the
	// share of its own episodes that must be wanted, to be preferred over singles.
	BatchMinCoverage float64
	// BatchMaxGroupRank is the worst group rank a preferred batch may come from; 0 means
	// any listed group (any group at all when no list is configured).
	BatchMaxGroupRank int
	// BackoffBase is the wait after the first fruitless search; it doubles per further
	// one, up to BackoffMax.
	BackoffBase time.Duration
	BackoffMax  time.Duration
	// ResultCap is the longest answer the source gives; a full answer counts as cut off.
	ResultCap int
	// Fallback is asked for a backfill query when the primary source errors, is blocked or
	// returns nothing (and for the remaining backfill queries of a run once the primary
	// failed). Its requests count against QueryBudget. Nil means no fallback.
	Fallback source.Source
	// Airing are the sources polled for their latest feed at the start of the airing stage,
	// ahead of the uploader feeds: release feeds of one group that carry info hashes (the
	// LatestFeed and InfoHash capabilities without TextSearch), such as SubsPlease. A release
	// they deliver is preferred over the same torrent from nyaa, and the nyaa feed of a group
	// they delivered releases of is skipped (saving a request). An empty list means none.
	Airing []source.Source
	// Indexers are searching sources the user added (Torznab: Prowlarr, Jackett). A backfill
	// query that leaves the series' wanted episodes uncovered at the primary and fallback
	// sources is repeated at each indexer, in order, within the indexer's own share of requests
	// per run (source.Budgeted); those requests do not count against QueryBudget. Their
	// latest feeds are polled with the feeds. A release they deliver ranks after the same
	// torrent from the primary and fallback sources.
	Indexers []source.Source
	// KnownAge is how long a stored release stays a candidate after it was last seen.
	KnownAge time.Duration
	// ManualQueries caps the query texts of one manual search (per source).
	ManualQueries int
	// RunCaps limit the picks of a run and of any 24 hours (the run-caps gate).
	RunCaps gates.RunCapsGate
	// Upgrades are the quality upgrade settings (docs/DESIGN.md §4.2.13); off unless Enabled.
	Upgrades config.Upgrades
	// FetchTorrent gets the .torrent file (or magnet link) behind a release link, to read
	// the episodes from the file list when the name does not give them. Nil: never read.
	FetchTorrent func(ctx context.Context, sourceName, link string) (source.Download, error)
	// SelectFiles: the download client can download single files of a torrent
	// (client.FileSelector), so a batch may be picked for a part of its episodes.
	SelectFiles bool
	Now         func() time.Time
}

// OptionsFrom maps the [planner] and [nyaa] config sections to Options. The tunables that
// are not options (docs/OPTIONS.md) keep the Default* values of this package.
func OptionsFrom(c *config.Config) Options {
	p := c.Planner
	return Options{
		FeedInterval: p.FeedInterval.Std(),
		Category:     p.Category,
		Filter:       c.Nyaa.Filter,
		RunCaps:      c.Gates.RunCaps,
		Upgrades:     c.Upgrades,
		FetchTorrent: FetchTorrent,
	}
}

func (o *Options) defaults() {
	if o.FeedInterval <= 0 {
		o.FeedInterval = DefaultFeedInterval
	}
	if o.Category == "" {
		o.Category = DefaultCategory
	}
	if o.QueryBudget <= 0 {
		o.QueryBudget = DefaultQueryBudget
	}
	if o.QueriesPerSeries <= 0 {
		o.QueriesPerSeries = DefaultQueriesPerSeries
	}
	if o.BatchMinCoverage <= 0 || o.BatchMinCoverage > 1 {
		o.BatchMinCoverage = DefaultBatchMinCoverage
	}
	if o.BackoffBase <= 0 {
		o.BackoffBase = DefaultBackoffBase
	}
	if o.BackoffMax < o.BackoffBase {
		o.BackoffMax = max(DefaultBackoffMax, o.BackoffBase)
	}
	if o.ResultCap <= 0 {
		o.ResultCap = DefaultResultCap
	}
	if o.KnownAge <= 0 {
		o.KnownAge = DefaultKnownAge
	}
	if o.ManualQueries <= 0 {
		o.ManualQueries = DefaultManualQueries
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Planner plans searches and picks releases. Build one per run with New: the rules
// engine and the recognition engine reflect the configuration at that moment.
type Planner struct {
	st    Store
	src   source.Source
	ident *recognition.Engine
	rules *rules.Engine
	opts  Options
	// airing are Options.Airing that can be polled; noSeeders names the sources whose
	// releases carry no seeder counts.
	airing    []source.Source
	indexers  []source.Source
	noSeeders map[string]bool
}

// New returns a Planner.
func New(st Store, src source.Source, ident *recognition.Engine, eng *rules.Engine, o Options) *Planner {
	o.defaults()
	pl := &Planner{st: st, src: src, ident: ident, rules: eng, opts: o, noSeeders: map[string]bool{}}
	all := append([]source.Source{src, o.Fallback}, o.Airing...)
	all = append(all, o.Indexers...)
	for _, s := range all {
		if s == nil {
			continue
		}
		if c, ok := source.CapabilitiesOf(s); ok && !c.Seeders {
			pl.noSeeders[s.Name()] = true
		}
	}
	for _, s := range o.Airing {
		if s == nil {
			continue
		}
		if c, ok := source.CapabilitiesOf(s); ok && c.LatestFeed && c.InfoHash && !c.TextSearch {
			pl.airing = append(pl.airing, s)
		}
	}
	for _, s := range o.Indexers {
		if s == nil {
			continue
		}
		if c, ok := source.CapabilitiesOf(s); !ok || c.InfoHash && (c.TextSearch || c.LatestFeed) {
			pl.indexers = append(pl.indexers, s)
		}
	}
	return pl
}

// Mode selects the stages of a run.
type Mode uint8

// Modes; the zero Mode means both.
const (
	ModeFeeds Mode = 1 << iota
	ModeBackfill
	ModeAll = ModeFeeds | ModeBackfill
)

// Request is one planning run.
type Request struct {
	// Wanted is the wanted calculator's output; series without wanted episodes are ignored,
	// and series that need attention are reported in Plan.Attention.
	Wanted []wanted.Result
	// Mode selects the stages; zero means ModeAll.
	Mode Mode
	// ForceFeeds polls the feeds even when FeedInterval has not passed since the last poll.
	ForceFeeds bool
	// IgnoreBackoff searches backed-off series too.
	IgnoreBackoff bool
}

// Purpose says why a query was sent.
type Purpose string

// Query purposes.
const (
	PurposeAiring   Purpose = "airing"   // the latest feed of an airing source (SubsPlease)
	PurposeFeed     Purpose = "feed"     // an uploader feed
	PurposeCategory Purpose = "category" // the category feed
	PurposeBackfill Purpose = "backfill" // a targeted search for one series
	PurposeManual   Purpose = "manual"   // a search the user started on the series page
)

// QueryLog is one request sent to the source.
type QueryLog struct {
	Purpose  Purpose
	SeriesID int64 // backfill only
	Query    source.Query
	// Source is the name of the source that was asked; Fallback is set when it was the
	// fallback source.
	Source   string
	Fallback bool
	Results  int
	// Truncated is set when the answer was as long as the source returns at most.
	Truncated bool
	Err       string
}

// Pick is a release chosen for download.
type Pick struct {
	SeriesID    int64
	SeriesTitle string
	// Episodes are the wanted episodes the release covers.
	Episodes []int
	Batch    bool
	Release  source.Release
	Info     release.Info
	Match    recognition.Match
	Reasons  []string
	// Upgrade is set when the release replaces the file of an episode on disk (§4.2.13);
	// Episodes is then that one episode.
	Upgrade *store.UpgradeSpec
	// Files is set when only the files of Episodes are downloaded; nil: the whole torrent.
	Files *store.FileSelection
}

// Unresolved are wanted episodes of one series that no pick covers.
type Unresolved struct {
	SeriesID    int64
	SeriesTitle string
	Episodes    []int
	Reason      string
}

// Held are episodes a gate keeps back: what the gates of the wanted calculation vetoed
// (grouped by gate and reason), and picks over the run caps.
type Held struct {
	SeriesID    int64
	SeriesTitle string
	Episodes    []int
	Gate        gates.Name
	Reason      string
	// Release is the title of a pick the run caps held back; empty for the other gates.
	Release string
}

// Attention is a series that is not planned because the library may hold its episodes in
// files the scan could not place (wanted.Result.Attention).
type Attention struct {
	SeriesID    int64
	SeriesTitle string
	// Episodes are the missing episodes that would be wanted otherwise.
	Episodes []int
	Reasons  []string
}

// Plan is the outcome of a run. Dispatch the Picks, store Decisions, and call Save to
// keep the search state.
type Plan struct {
	At         time.Time
	Picks      []Pick
	Unresolved []Unresolved
	// Attention are the series left out until the user maps their folder.
	Attention []Attention
	// Held are the episodes the gates keep back, with the reasons.
	Held []Held
	// GaveUp are the wanted episodes no release is picked for any more: too many died.
	GaveUp  []GaveUp
	Queries []QueryLog
	// Budget is the query budget the run had.
	Budget int
	// FeedsPolled is set when the feeds were polled (Save stamps the time).
	FeedsPolled bool
	// States are the backfill states to store (Save writes them).
	States []store.SearchState
	// Errors are source failures; the plan is built from what was found before them.
	Errors []string

	cands     []rules.Candidate
	verdicts  []string
	reasons   [][]string
	seriesIDs map[int64]bool
}

// Decisions returns the decision rows of every candidate of a series with wanted
// episodes, with the planner's verdicts.
func (p *Plan) Decisions(runID int64) []store.Decision {
	out := make([]store.Decision, len(p.cands))
	for i := range p.cands {
		d := store.Decision{RunID: runID, InfoHash: p.cands[i].Release.InfoHash,
			Verdict: p.verdicts[i], Reasons: slices.Clone(p.reasons[i])}
		if id := p.cands[i].Match.SeriesID; id != 0 {
			d.SeriesID = &id
		}
		out[i] = d
	}
	return out
}

// Save stores the search state of the run: backoff per series and the feed poll time.
func (pl *Planner) Save(ctx context.Context, p *Plan) error {
	for _, st := range p.States {
		if err := pl.st.SaveSearchState(ctx, st); err != nil {
			return err
		}
	}
	if p.FeedsPolled {
		v := []byte(strconv.FormatInt(p.At.Unix(), 10))
		if err := pl.st.CacheSet(ctx, feedStampKey, v, 0); err != nil {
			return err
		}
	}
	return nil
}

// target is a series with wanted episodes.
type target struct {
	series *store.Series
	title  string
	wanted []int
	want   map[int]bool
	// requested are wanted episodes the user asked for again: a release downloaded (and
	// completed) before may be picked for them.
	requested map[int]bool
	// replace are the wanted episodes on disk the user asked to replace: only a
	// single-episode release that was never downloaded is picked for them, as an upgrade of
	// the file, so the file is replaced once the new one is there.
	replace map[int]store.Replacement
	cands   []int // indices into run.cands
	state   *store.SearchState
	// gaveUp are the episodes left out of wanted because too many of their releases died.
	gaveUp map[int]bool
	// fromList and listWhy say, by info hash, that a candidate's episodes were read from the
	// torrent's file list, or why they could not be.
	fromList, listWhy map[string]string
	// maps are the file lists of batches that can be downloaded in part, by info hash;
	// wholeWhy says why another partly wanted batch cannot. partial are the episodes of the
	// completed partial downloads (run.partial).
	maps     map[string]*torrentMap
	wholeWhy map[string]string
	partial  map[string][]int
	// upgradable are the episodes on disk whose file a better release may replace, and
	// tried the hashes an upgrade of the series was tried with (any outcome, also rejected).
	upgradable map[int]upgrade.File
	tried      map[string]bool

	// backfill outcome
	searched   bool
	queries    int
	backedOff  bool
	noBudget   bool
	sourceDown bool
	// found is set when a query of this run returned releases; fbAsked when the fallback
	// source was asked because the primary found nothing (done once per series).
	found, fbAsked bool
	next           time.Time
}

// run is the state of one Plan call.
type run struct {
	pl      *Planner
	now     time.Time
	plan    *Plan
	targets map[int64]*target
	order   []int64 // target IDs, ascending
	cands   []rules.Candidate
	byHash  map[string]int
	dl      map[string]store.DownloadState
	budget  int
	down    bool // no source can be asked any more this run
	// primaryDown is set when the primary source failed; backfill queries go to the
	// fallback source, if there is one.
	primaryDown bool
	fbDown      bool // the fallback source failed
	// idxUsed counts the requests sent to each indexer this run; idxDown names the ones that
	// failed.
	idxUsed map[string]int
	idxDown map[string]bool
	// viaFallback maps the info hashes the fallback source delivered (and the primary
	// did not) to why it was asked.
	viaFallback map[string]string
	// airingGroups are the release groups (lower case) the airing sources delivered releases
	// of this run; their nyaa feeds are not polled. alsoOn maps the info hashes of airing
	// releases that the other sources delivered too to the name of that source.
	airingGroups map[string]bool
	alsoOn       map[string]string
	matched      map[string]bool
	// listed are the episodes read from file lists, by candidate key; fetches counts the
	// .torrent files asked for this run, and fetchDown names the hosts not to ask again.
	listed    map[string]release.Episodes
	partial   map[string][]int // the episodes of completed partial downloads, by info hash
	fetches   int
	fetchDown map[string]bool
	// addedLastDay counts the downloads added in the 24 hours before now (run caps).
	addedLastDay int
}

// Plan runs the stages selected by req and returns the plan. Source failures end the
// searching but not the run; store failures and cancellation are errors.
func (pl *Planner) Plan(ctx context.Context, req Request) (*Plan, error) {
	r := &run{
		pl: pl, now: pl.opts.Now(), byHash: map[string]int{}, targets: map[int64]*target{},
		dl: map[string]store.DownloadState{}, budget: pl.opts.QueryBudget, matched: map[string]bool{},
		viaFallback: map[string]string{}, idxUsed: map[string]int{}, idxDown: map[string]bool{},
		airingGroups: map[string]bool{}, alsoOn: map[string]string{},
		listed: map[string]release.Episodes{}, fetchDown: map[string]bool{}, partial: map[string][]int{},
	}
	r.plan = &Plan{At: r.now, Budget: pl.opts.QueryBudget, seriesIDs: map[int64]bool{}}
	if err := r.load(ctx, req.Wanted); err != nil {
		return nil, err
	}
	mode := req.Mode
	if mode == 0 {
		mode = ModeAll
	}
	if len(r.targets) == 0 {
		// Nothing is wanted, but a release of an airing series that is seen now can make its
		// next episode wanted: poll the feeds when due; never search.
		// An empty catalog (a fresh install) has nothing to wait for.
		series, err := pl.st.ListSeries(ctx)
		if err != nil {
			return nil, err
		}
		if mode&ModeFeeds != 0 && slices.ContainsFunc(series, func(s store.Series) bool { return s.Monitored }) {
			due, err := r.feedsDue(ctx)
			if err != nil {
				return nil, err
			}
			if due || req.ForceFeeds {
				if err := r.feeds(ctx); err != nil {
					return nil, err
				}
			}
		}
		return r.plan, nil
	}
	if err := r.known(ctx); err != nil {
		return nil, err
	}
	if mode&ModeFeeds != 0 {
		due, err := r.feedsDue(ctx)
		if err != nil {
			return nil, err
		}
		if due || req.ForceFeeds {
			if err := r.feeds(ctx); err != nil {
				return nil, err
			}
		}
	}
	// Before the searches, so that a release already known to cover episodes saves them.
	if err := r.resolve(ctx, r.order...); err != nil {
		return nil, err
	}
	if mode&ModeBackfill != 0 {
		if err := r.backfill(ctx, req.IgnoreBackoff); err != nil {
			return nil, err
		}
		// A search for one series may have brought releases of another.
		if err := r.resolve(ctx, r.order...); err != nil {
			return nil, err
		}
	}
	r.finish(mode)
	return r.plan, nil
}

func (r *run) load(ctx context.Context, results []wanted.Result) error {
	series, err := r.pl.st.ListSeries(ctx)
	if err != nil {
		return err
	}
	byID := make(map[int64]*store.Series, len(series))
	for i := range series {
		byID[series[i].ID] = &series[i]
	}
	states, err := r.pl.st.ListSearchStates(ctx)
	if err != nil {
		return err
	}
	ups, err := r.upgradable(ctx, byID, results)
	if err != nil {
		return err
	}
	reps, err := r.pl.st.ListReplacements(ctx)
	if err != nil {
		return err
	}
	repl := map[int64]map[int]store.Replacement{}
	for _, x := range reps {
		if repl[x.SeriesID] == nil {
			repl[x.SeriesID] = map[int]store.Replacement{}
		}
		repl[x.SeriesID][x.Episode] = x
	}
	dls, err := r.pl.st.ListDownloads(ctx)
	if err != nil {
		return err
	}
	bySeries := map[int64][]store.Download{}
	for _, d := range dls {
		r.dl[d.InfoHash] = d.State
		if d.Partial && d.State == store.DownloadCompleted {
			r.partial[d.InfoHash] = d.Episodes
		}
		if d.SeriesID != nil {
			bySeries[*d.SeriesID] = append(bySeries[*d.SeriesID], d)
		}
	}
	for _, w := range results {
		s := byID[w.SeriesID]
		if s != nil {
			r.plan.Held = append(r.plan.Held, held(s, w)...)
		}
		if s != nil && len(w.Wanted) == 0 && ups[s.ID] != nil {
			// Nothing is missing, but files may be upgraded: a target without wanted episodes
			// takes part in the known releases and the feeds, never in backfill searches.
			t := &target{series: s, title: seriesTitle(s), want: map[int]bool{}, requested: map[int]bool{}}
			t.upgradable, t.tried = ups[s.ID].files, ups[s.ID].tried
			r.targets[s.ID] = t
			r.order = append(r.order, s.ID)
			r.plan.seriesIDs[s.ID] = true
			continue
		}
		if s != nil && len(w.Attention) > 0 {
			r.plan.Attention = append(r.plan.Attention, Attention{SeriesID: s.ID, SeriesTitle: seriesTitle(s),
				Episodes: w.ExcludedBy(wanted.ReasonAttention), Reasons: slices.Clone(w.Attention)})
		}
		if s == nil || len(w.Wanted) == 0 {
			continue
		}
		t := &target{series: s, title: seriesTitle(s), wanted: slices.Clone(w.Wanted), want: map[int]bool{},
			requested: map[int]bool{}, replace: map[int]store.Replacement{}, gaveUp: map[int]bool{}, partial: r.partial}
		if MayGiveUp(bySeries[s.ID]) {
			hist, err := r.pl.st.ListEpisodeHistory(ctx, s.ID, 0, 0)
			if err != nil {
				return err
			}
			if g := GaveUpEpisodes(bySeries[s.ID], hist, t.wanted); len(g) > 0 {
				slices.Sort(g)
				r.plan.GaveUp = append(r.plan.GaveUp, GaveUp{SeriesID: s.ID, SeriesTitle: t.title, Episodes: g})
				for _, e := range g {
					t.gaveUp[e] = true
				}
				// Not searched for, not picked: the candidates say why (options).
				t.wanted = slices.DeleteFunc(t.wanted, func(e int) bool { return t.gaveUp[e] })
			}
		}
		slices.Sort(t.wanted)
		for _, e := range t.wanted {
			t.want[e] = true
		}
		for _, e := range w.Requested {
			if x, ok := repl[s.ID][e]; ok && slices.Contains(w.Replace, e) {
				t.replace[e] = x // not "requested": a release downloaded before is not picked again
				continue
			}
			t.requested[e] = true
		}
		if st, ok := states[s.ID]; ok {
			t.state = &st
		}
		if u := ups[s.ID]; u != nil {
			t.upgradable, t.tried = u.files, u.tried
		}
		r.targets[s.ID] = t
		r.order = append(r.order, s.ID)
		r.plan.seriesIDs[s.ID] = true
	}
	slices.Sort(r.order)
	if r.pl.opts.RunCaps.Enabled && r.pl.opts.RunCaps.PerDay > 0 {
		if r.addedLastDay, err = r.pl.st.CountDownloadsSince(ctx, r.now.Add(-24*time.Hour)); err != nil {
			return err
		}
	}
	return nil
}

// held groups the gate vetoes of a wanted result by gate and reason.
func held(s *store.Series, w wanted.Result) []Held {
	var out []Held
	at := map[[2]string]int{}
	for _, e := range w.Gated() {
		k := [2]string{string(e.Gate), e.Detail}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, Held{SeriesID: s.ID, SeriesTitle: seriesTitle(s), Gate: e.Gate, Reason: e.Detail})
		}
		out[i].Episodes = append(out[i].Episodes, e.Episode)
	}
	return out
}

// HeldRanges formats the held episodes as "1-3, 5".
func (h Held) HeldRanges() string { return formatEpisodes(h.Episodes) }

func seriesTitle(s *store.Series) string {
	return store.DisplayTitle(s.ID, s.TitleRomaji, s.TitleEnglish, s.TitleNative)
}

// known adds the recently seen releases of the target series as candidates.
func (r *run) known(ctx context.Context) error {
	rels, err := r.pl.st.ListRecentReleases(ctx, r.order, r.now.Add(-r.pl.opts.KnownAge))
	if err != nil {
		return err
	}
	for _, sr := range rels {
		rel := source.Release{
			Source: sr.Source, InfoHash: sr.InfoHash, Title: sr.Title, Link: sr.Link, ViewURL: sr.ViewURL,
			Size: sr.Size, Seeders: sr.Seeders, Leechers: sr.Leechers, Trusted: sr.Trusted, Remake: sr.Remake,
		}
		if sr.PubDate != nil {
			rel.PubDate = *sr.PubDate
		}
		r.matched[sr.InfoHash] = true // its match is stored already
		if err := r.add(ctx, rel); err != nil {
			return err
		}
	}
	return nil
}

// add identifies a release, records the match and keeps it as a candidate when it
// belongs to a target series. A release seen twice keeps the newer data.
func (r *run) add(ctx context.Context, rel source.Release) error {
	if rel.InfoHash == "" {
		return nil
	}
	info := release.Parse(rel.Title)
	m := r.pl.ident.IdentifyRelease(rel.Title, rel.InfoHash)
	if !r.matched[rel.InfoHash] {
		r.matched[rel.InfoHash] = true
		if err := r.pl.st.SetReleaseMatch(ctx, rel.InfoHash, releaseMatch(info, m)); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	t := r.targets[m.SeriesID]
	if t == nil {
		return nil
	}
	c := rules.Candidate{Release: rel, Info: info, Match: m, Series: t.series, SeedersUnknown: r.pl.noSeeders[rel.Source]}
	// The index is per series: one torrent seen under two titles is a candidate of each.
	key := candidateKey(m.SeriesID, rel.InfoHash)
	// A newer copy of a release keeps the episodes already read from its file list.
	if eps, ok := r.listed[key]; ok && c.Match.Episodes == nil && c.Info.Episodes == nil {
		c.Match.Episodes = &eps
	}
	if i, ok := r.byHash[key]; ok {
		old := &r.cands[i]
		switch {
		case r.isAiring(old.Release) && !r.isAiring(rel):
			// The airing source's copy is preferred; the same torrent from another source
			// only adds what the feed lacks (seeders, flags).
			if !r.pl.noSeeders[rel.Source] {
				old.Release.Seeders, old.Release.Leechers, old.Release.Downloads = rel.Seeders, rel.Leechers, rel.Downloads
				old.SeedersUnknown = false
			}
			old.Release.Trusted, old.Release.Remake = rel.Trusted, rel.Remake
			r.alsoOn[rel.InfoHash] = rel.Source
		case r.isAiring(rel) && !r.isAiring(old.Release):
			// The reverse: keep the other copy's data, prefer the airing source.
			c.Release.Seeders, c.Release.Leechers, c.Release.Downloads = old.Release.Seeders, old.Release.Leechers, old.Release.Downloads
			c.Release.Trusted, c.Release.Remake = old.Release.Trusted, old.Release.Remake
			c.SeedersUnknown = old.SeedersUnknown
			r.alsoOn[rel.InfoHash] = old.Release.Source
			*old = c
		case r.rank(rel) <= r.rank(old.Release):
			// The same torrent from two sources is one candidate; the better-ranked copy wins
			// (primary, then fallback, then indexers).
			*old = c
		}
		return nil
	}
	r.byHash[key] = len(r.cands)
	t.cands = append(t.cands, len(r.cands))
	r.cands = append(r.cands, c)
	return nil
}

func releaseMatch(info release.Info, m recognition.Match) store.ReleaseMatch {
	rm := store.ReleaseMatch{IsBatch: info.IsBatch, Confidence: m.Confidence, Parsed: info}
	if !m.Identified {
		return rm
	}
	id := m.SeriesID
	rm.SeriesID = &id
	if eps := m.Episodes; eps != nil { // not the name's numbers: they may be another entry's
		from, to := int(eps.First), int(eps.Last)
		rm.EpFrom, rm.EpTo = &from, &to
	}
	return rm
}

// isAiring reports whether rel came from one of the airing sources.
func (r *run) isAiring(rel source.Release) bool {
	for _, s := range r.pl.airing {
		if rel.Source == s.Name() {
			return true
		}
	}
	return false
}

// isFallback reports whether rel came from the fallback source or an indexer: any source
// but the primary.
func (r *run) isFallback(rel source.Release) bool {
	return r.rank(rel) > 0
}

// rank orders the sources a duplicate release is taken from: 0 the primary (and airing)
// sources, 1 the fallback, 2 an indexer.
func (r *run) rank(rel source.Release) int {
	if r.isIndexer(rel.Source) {
		return 2
	}
	fb := r.pl.opts.Fallback
	if fb != nil && rel.Source == fb.Name() && rel.Source != r.pl.src.Name() {
		return 1
	}
	return 0
}

func (r *run) isIndexer(name string) bool {
	for _, s := range r.pl.indexers {
		if s.Name() == name && name != r.pl.src.Name() {
			return true
		}
	}
	return false
}

// updateDown sets down once no source can be asked any more.
func (r *run) updateDown() {
	r.down = r.primaryDown && (r.pl.opts.Fallback == nil || r.fbDown) && !r.indexersLeft()
}

// indexersLeft reports whether a backfill query can still go to some indexer.
func (r *run) indexersLeft() bool {
	for _, s := range r.pl.indexers {
		if r.canAsk(s) {
			return true
		}
	}
	return false
}

// share is the most requests per run the indexer gets.
func share(s source.Source) int {
	if b, ok := s.(source.Budgeted); ok && b.QueryShare() > 0 {
		return b.QueryShare()
	}
	return DefaultIndexerShare
}

// canAsk reports whether the indexer can take another text query this run.
func (r *run) canAsk(s source.Source) bool {
	if r.idxDown[s.Name()] || r.idxUsed[s.Name()] >= share(s) {
		return false
	}
	c, ok := source.CapabilitiesOf(s)
	return !ok || c.TextSearch
}

// search sends one query if the budget and the sources allow it (searchMain). A backfill
// query that leaves the series' wanted episodes uncovered goes to the indexers as well.
func (r *run) search(ctx context.Context, purpose Purpose, seriesID int64, q source.Query) (n int, truncated, ok bool, err error) {
	n, truncated, ok, err = r.searchMain(ctx, purpose, seriesID, q)
	if err != nil || purpose != PurposeBackfill || len(r.pl.indexers) == 0 {
		return n, truncated, ok, err
	}
	t := r.targets[seriesID]
	if t == nil || len(r.selectFor(t).covered) >= len(t.wanted) {
		return n, truncated, ok, nil
	}
	in, itrunc, asked, err := r.searchIndexers(ctx, t, q.Text)
	return n + in, truncated || itrunc, ok || asked, err
}

// searchIndexers repeats a text query at each indexer that has requests left, until the
// series' wanted episodes are covered. Indexers use their own category settings, so the
// primary source's category, filter and uploader do not go along.
func (r *run) searchIndexers(ctx context.Context, t *target, text string) (n int, truncated, asked bool, err error) {
	for _, s := range r.pl.indexers {
		if !r.canAsk(s) {
			continue
		}
		r.idxUsed[s.Name()]++
		rels, serr := r.query(ctx, s, true, PurposeBackfill, t.series.ID, source.Query{Text: text})
		if serr != nil {
			if ctx.Err() != nil {
				return n, truncated, asked, ctx.Err()
			}
			r.idxDown[s.Name()] = true
			r.updateDown()
			continue
		}
		asked = true
		got, cut, terr := r.take(ctx, rels, "the other sources left episodes uncovered")
		n, truncated = n+got, truncated || cut
		if terr != nil {
			return n, truncated, asked, terr
		}
		if got > 0 {
			t.found = true
		}
		if len(r.selectFor(t).covered) >= len(t.wanted) {
			break
		}
	}
	return n, truncated, asked, nil
}

// searchMain sends one query if the budget and the sources allow it. ok is false when it
// was not sent. A backfill query that the primary source fails or answers with nothing is
// repeated at the fallback source, if there is one; that costs another request of the
// budget. Once the primary failed, the remaining backfill queries go to the fallback only.
func (r *run) searchMain(ctx context.Context, purpose Purpose, seriesID int64, q source.Query) (n int, truncated, ok bool, err error) {
	if r.down || r.budget <= 0 {
		return 0, false, false, nil
	}
	q.Category, q.Filter = r.pl.opts.Category, r.pl.opts.Filter
	fb := r.pl.opts.Fallback
	useFallback := purpose == PurposeBackfill && fb != nil && !r.fbDown
	t := r.targets[seriesID]
	primary := r.pl.src.Name()

	var why string
	sent := false
	if r.primaryDown {
		if !useFallback {
			return 0, false, false, nil
		}
		why = primary + " failed earlier in the run"
	} else {
		r.budget--
		rels, serr := r.query(ctx, r.pl.src, false, purpose, seriesID, q)
		if serr == nil {
			n, truncated, err = r.take(ctx, rels, "")
			if t != nil && n > 0 {
				t.found = true
			}
			// An empty answer is only worth a fallback request when nothing was found for
			// the series yet: its other titles often find nothing on purpose.
			if err != nil || n > 0 || !useFallback || t == nil || t.found || t.fbAsked {
				return n, truncated, true, err
			}
			t.fbAsked = true
			sent, why = true, primary+" found nothing"
		} else {
			if ctx.Err() != nil {
				return 0, false, false, ctx.Err()
			}
			r.primaryDown = true
			r.updateDown()
			if !useFallback {
				return 0, false, false, nil
			}
			why = primary + " failed: " + serr.Error()
		}
	}
	if r.budget <= 0 {
		return 0, false, sent, nil
	}
	r.budget--
	rels, serr := r.query(ctx, fb, true, purpose, seriesID, q)
	if serr != nil {
		if ctx.Err() != nil {
			return 0, false, false, ctx.Err()
		}
		r.fbDown = true
		r.updateDown()
		return 0, false, sent, nil
	}
	n, truncated, err = r.take(ctx, rels, why)
	if t != nil && n > 0 {
		t.found = true
	}
	return n, truncated, true, err
}

// query sends one request to src and logs it. A source failure is recorded in the plan
// and returned; it ends the searching at that source, not the run.
func (r *run) query(ctx context.Context, src source.Source, fallback bool, purpose Purpose, seriesID int64,
	q source.Query) ([]source.Release, error) {
	log := QueryLog{Purpose: purpose, SeriesID: seriesID, Query: q, Source: src.Name(), Fallback: fallback}
	rels, err := src.Search(ctx, q)
	if err != nil {
		if ctx.Err() == nil {
			log.Err = err.Error()
			r.plan.Queries = append(r.plan.Queries, log)
			r.plan.Errors = append(r.plan.Errors, fmt.Sprintf("%s query %q at %s: %v", purpose, describeQuery(q), src.Name(), err))
		}
		return nil, err
	}
	log.Results = len(rels)
	log.Truncated = len(rels) >= r.pl.opts.ResultCap
	r.plan.Queries = append(r.plan.Queries, log)
	return rels, nil
}

// take identifies the releases of an answer and keeps the ones of the target series. why
// is set for the fallback source's answers: it is noted for the releases the primary
// source did not deliver.
func (r *run) take(ctx context.Context, rels []source.Release, why string) (n int, truncated bool, err error) {
	for _, rel := range rels {
		if why != "" && !r.matched[rel.InfoHash] && r.viaFallback[rel.InfoHash] == "" {
			r.viaFallback[rel.InfoHash] = why
		}
		if err := r.add(ctx, rel); err != nil {
			return 0, false, err
		}
	}
	return len(rels), len(rels) >= r.pl.opts.ResultCap, nil
}

func describeQuery(q source.Query) string {
	switch {
	case q.User != "" && q.Text != "":
		return "u=" + q.User + " " + q.Text
	case q.User != "":
		return "u=" + q.User
	case q.Text != "":
		return q.Text
	case q.Category == "":
		return "latest feed"
	default:
		return "c=" + q.Category
	}
}

func (r *run) feedsDue(ctx context.Context) (bool, error) {
	b, err := r.pl.st.CacheGet(ctx, feedStampKey)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	sec, perr := strconv.ParseInt(string(b), 10, 64)
	if perr != nil {
		return true, nil //nolint:nilerr // a garbled stamp just means "poll now"
	}
	return r.now.Sub(time.Unix(sec, 0)) >= r.pl.opts.FeedInterval, nil
}

// airing polls the latest feed of each airing source. A failing source ends nothing: the
// error is in the plan and the nyaa feeds are polled as without it.
func (r *run) airing(ctx context.Context) error {
	for _, s := range r.pl.airing {
		if r.budget <= 0 {
			return nil
		}
		r.budget--
		rels, err := r.query(ctx, s, false, PurposeAiring, 0, source.Query{})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		r.plan.FeedsPolled = true
		for _, rel := range rels {
			if g := lower(release.Parse(rel.Title).Group); g != "" {
				r.airingGroups[g] = true
			}
		}
		if _, _, err := r.take(ctx, rels, ""); err != nil {
			return err
		}
	}
	return nil
}

// indexerFeeds polls the latest feed of each indexer that has one, within its share.
func (r *run) indexerFeeds(ctx context.Context) error {
	for _, s := range r.pl.indexers {
		if c, ok := source.CapabilitiesOf(s); (ok && !c.LatestFeed) || r.idxDown[s.Name()] || r.idxUsed[s.Name()] >= share(s) {
			continue
		}
		r.idxUsed[s.Name()]++
		rels, err := r.query(ctx, s, true, PurposeFeed, 0, source.Query{})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.idxDown[s.Name()] = true
			r.updateDown()
			continue
		}
		r.plan.FeedsPolled = true
		if _, _, err := r.take(ctx, rels, "latest feed"); err != nil {
			return err
		}
	}
	return nil
}

// feeds polls the uploader feeds and the category feed.
func (r *run) feeds(ctx context.Context) error {
	if err := r.airing(ctx); err != nil {
		return err
	}
	if err := r.indexerFeeds(ctx); err != nil {
		return err
	}
	users := r.pl.rules.Groups(0)
	seen := map[string]bool{}
	for _, u := range users {
		if u == "" || seen[lower(u)] {
			continue
		}
		seen[lower(u)] = true
		if r.airingGroups[lower(u)] {
			continue // an airing source delivered this group's releases already
		}
		_, _, ok, err := r.search(ctx, PurposeFeed, 0, source.Query{User: u})
		if err != nil {
			return err
		}
		r.plan.FeedsPolled = r.plan.FeedsPolled || ok
	}
	_, _, ok, err := r.search(ctx, PurposeCategory, 0, source.Query{})
	r.plan.FeedsPolled = r.plan.FeedsPolled || ok
	return err
}

// backfill searches the series whose wanted episodes are not covered yet, most overdue
// first.
func (r *run) backfill(ctx context.Context, ignoreBackoff bool) error {
	order := slices.Clone(r.order)
	sort.SliceStable(order, func(i, j int) bool {
		a, b := r.targets[order[i]].state, r.targets[order[j]].state
		switch {
		case a == nil || b == nil:
			return a == nil && b != nil
		default:
			return a.NextSearchAt.Before(b.NextSearchAt)
		}
	})
	for _, id := range order {
		t := r.targets[id]
		if err := r.resolve(ctx, id); err != nil { // another series' search may have found some
			return err
		}
		before := len(r.selectFor(t).covered)
		if before == len(t.wanted) {
			continue
		}
		if t.state != nil && !ignoreBackoff && t.state.BacksOff(t.wanted, r.now) {
			t.backedOff, t.next = true, t.state.NextSearchAt
			continue
		}
		if r.down {
			t.sourceDown = true
			continue
		}
		if r.budget <= 0 {
			t.noBudget = true
			continue
		}
		if err := r.searchSeries(ctx, t); err != nil {
			return err
		}
		if err := r.resolve(ctx, id); err != nil {
			return err
		}
		if !t.searched {
			continue // nothing was sent: budget or source gone before the first query
		}
		r.recordState(t, before, len(r.selectFor(t).covered))
	}
	return nil
}

// recordState updates the backoff of a series after its search.
func (r *run) recordState(t *target, before, after int) {
	st := store.SearchState{SeriesID: t.series.ID, LastSearchAt: r.now, Wanted: slices.Clone(t.wanted)}
	prev := 0
	if t.state != nil && !t.state.NewWanted(t.wanted) {
		prev = t.state.Attempts
	}
	switch {
	case after > before:
		st.NextSearchAt = r.now
		st.Note = fmt.Sprintf("found releases for %d more wanted episodes", after-before)
	case t.sourceDown || t.noBudget:
		return // an interrupted search proves nothing
	default:
		st.Attempts = prev + 1
		st.NextSearchAt = r.now.Add(r.pl.backoff(st.Attempts))
		st.Note = "nothing usable found for episodes " + formatEpisodes(t.wanted)
	}
	t.next = st.NextSearchAt
	t.state = &st
	r.plan.States = append(r.plan.States, st)
}

// backoff is the wait after the n-th fruitless search in a row.
func (pl *Planner) backoff(n int) time.Duration {
	d := pl.opts.BackoffBase
	for i := 1; i < n && d < pl.opts.BackoffMax; i++ {
		d *= 2
	}
	return min(d, pl.opts.BackoffMax)
}

// searchSeries sends the targeted queries of one series until its wanted episodes are
// covered or its share of the budget is spent.
func (r *run) searchSeries(ctx context.Context, t *target) error {
	titles, err := r.searchTitles(ctx, t.series)
	if err != nil {
		return err
	}
	send := func(text string) (truncated, done bool, err error) {
		if t.queries >= r.pl.opts.QueriesPerSeries {
			return false, true, nil
		}
		_, truncated, ok, err := r.search(ctx, PurposeBackfill, t.series.ID, source.Query{Text: text})
		if err != nil || !ok {
			if !ok && r.down {
				t.sourceDown = true
			}
			if !ok && !r.down && r.budget <= 0 {
				t.noBudget = true // cut short: the other titles were never tried
			}
			return false, true, err
		}
		t.searched = true
		t.queries++
		return truncated, len(r.selectFor(t).covered) == len(t.wanted), nil
	}
	finished := t.series.AiringStatus == wanted.StatusFinished
	groups := r.pl.rules.Groups(t.series.ID)
	for _, title := range titles {
		truncated, done, err := send(title)
		if err != nil || done {
			return err
		}
		if !truncated {
			continue // the answer held every match for this title; refining finds nothing new
		}
		var refine []string
		if finished && len(r.uncovered(t)) > 1 {
			refine = append(refine, title+" batch")
		}
		for _, g := range groups[:min(len(groups), 2)] {
			refine = append(refine, title+" "+searchText(g))
		}
		for _, q := range refine {
			if _, done, err := send(q); err != nil || done {
				return err
			}
		}
	}
	return nil
}

func (r *run) uncovered(t *target) []int {
	cov := r.selectFor(t).covered
	var out []int
	for _, e := range t.wanted {
		if !cov[e] {
			out = append(out, e)
		}
	}
	return out
}

// selectFor evaluates the candidates of one series and chooses its picks. Filtering is
// per candidate and ranking per series, so evaluating one series alone gives the same
// results as evaluating everything.
func (r *run) selectFor(t *target) selection {
	cands := make([]rules.Candidate, len(t.cands))
	for i, ci := range t.cands {
		cands[i] = r.cands[ci]
	}
	res := r.pl.rules.Evaluate(cands)
	return r.pl.choose(t, cands, res, r.dl)
}

// finish runs the final selection of every series and fills the plan.
func (r *run) finish(mode Mode) {
	p := r.plan
	for _, id := range r.order {
		t := r.targets[id]
		cands := make([]rules.Candidate, len(t.cands))
		for i, ci := range t.cands {
			cands[i] = r.cands[ci]
		}
		res := r.pl.rules.Evaluate(cands)
		sel := r.pl.choose(t, cands, res, r.dl)
		for i := range cands {
			if note := t.fromList[cands[i].Release.InfoHash]; note != "" {
				res[i].Reasons = append(slices.Clone(res[i].Reasons), note)
			}
		}
		for _, up := range r.pl.chooseUpgrades(t, cands, res, r.dl, &sel) {
			c := &cands[up.idx]
			p.Picks = append(p.Picks, Pick{
				SeriesID: id, SeriesTitle: t.title, Episodes: []int{up.spec.Episode}, Release: c.Release, Info: c.Info,
				Match: c.Match, Upgrade: &up.spec,
				Reasons: append(slices.Clone(res[up.idx].Reasons), r.sourceReason(c.Release), "picked: "+up.spec.Reason),
			})
		}
		for _, pk := range sel.picks {
			c := &cands[pk.opt.idx]
			p.Picks = append(p.Picks, Pick{
				SeriesID: id, SeriesTitle: t.title, Episodes: pk.opt.wanted, Batch: pk.opt.batch,
				Release: c.Release, Info: c.Info, Match: c.Match, Upgrade: replaceSpec(t, pk.opt, c), Files: pk.opt.files,
				Reasons: append(slices.Clone(res[pk.opt.idx].Reasons), r.sourceReason(c.Release), pk.reason),
			})
		}
		for i := range cands {
			verdict, reasons := res[i].Verdict(), slices.Clone(res[i].Reasons)
			switch {
			case sel.picked[i] && sel.upgrades[i]:
				verdict = store.VerdictPicked
				reasons = append(reasons, r.sourceReason(cands[i].Release), "picked: "+sel.why[i])
			case sel.picked[i]:
				verdict = store.VerdictPicked
				reasons = append(reasons, r.sourceReason(cands[i].Release), sel.why[i])
			case res[i].Accepted:
				verdict = store.VerdictSkipped
				if why := sel.why[i]; why != "" {
					reasons = append(reasons, why)
				}
			}
			p.cands = append(p.cands, cands[i])
			p.verdicts = append(p.verdicts, verdict)
			p.reasons = append(p.reasons, reasons)
		}
		var missing []int
		for _, e := range t.wanted {
			if !sel.covered[e] {
				missing = append(missing, e)
			}
		}
		if len(missing) > 0 {
			p.Unresolved = append(p.Unresolved, Unresolved{SeriesID: id, SeriesTitle: t.title,
				Episodes: missing, Reason: r.unresolvedReason(t, mode, cands, res, missing)})
		}
	}
	sort.SliceStable(p.Picks, func(i, j int) bool {
		if p.Picks[i].SeriesID != p.Picks[j].SeriesID {
			return p.Picks[i].SeriesID < p.Picks[j].SeriesID
		}
		return p.Picks[i].Episodes[0] < p.Picks[j].Episodes[0]
	})
	r.capPicks()
}

// capPicks holds back the picks over the run caps: picks for episodes the user asked for
// again first, then in plan order (series, then episode). A held pick is a skipped
// decision with the cap as its reason; its episodes are not unresolved, only postponed.
func (r *run) capPicks() {
	p := r.plan
	n, why := r.pl.opts.RunCaps.Allowance(r.addedLastDay)
	if n < 0 || len(p.Picks) <= n {
		return
	}
	order := make([]int, len(p.Picks))
	for i := range order {
		order[i] = i
	}
	// Requested episodes first, then missing ones, upgrades last: replacing a file that is
	// there matters least.
	class := func(pk Pick) int {
		t := r.targets[pk.SeriesID]
		_, replace := t.replace[pk.Episodes[0]]
		switch {
		case pk.Upgrade != nil && replace: // a replacement the user asked for
			return 0
		case pk.Upgrade != nil:
			return 2
		case slices.ContainsFunc(pk.Episodes, func(e int) bool { return t.requested[e] }):
			return 0
		}
		return 1
	}
	sort.SliceStable(order, func(i, j int) bool {
		return class(p.Picks[order[i]]) < class(p.Picks[order[j]])
	})
	keep := map[int]bool{}
	for _, i := range order[:n] {
		keep[i] = true
	}
	byHash := map[string]int{}
	for i := range p.cands {
		byHash[p.cands[i].Release.InfoHash] = i
	}
	var kept []Pick
	for i, pk := range p.Picks {
		if keep[i] {
			kept = append(kept, pk)
			continue
		}
		p.Held = append(p.Held, Held{SeriesID: pk.SeriesID, SeriesTitle: pk.SeriesTitle, Episodes: pk.Episodes,
			Gate: gates.RunCaps, Reason: why, Release: pk.Release.Title})
		if ci, ok := byHash[pk.Release.InfoHash]; ok {
			p.verdicts[ci] = store.VerdictSkipped
			p.reasons[ci] = append(p.reasons[ci], why)
		}
	}
	p.Picks = kept
}

// sourceReason says which source a picked release came from.
func (r *run) sourceReason(rel source.Release) string {
	switch {
	case rel.Source == "":
		return "source unknown"
	case r.isAiring(rel):
		why := "source: " + rel.Source + " (airing feed"
		if other := r.alsoOn[rel.InfoHash]; other != "" {
			why += ", preferred over " + other
		}
		return why + ")"
	case r.isFallback(rel):
		why := r.viaFallback[rel.InfoHash]
		if why == "" {
			why = "stored by an earlier run"
		}
		kind := "fallback"
		if r.isIndexer(rel.Source) {
			kind = "indexer"
		}
		return "source: " + rel.Source + " (" + kind + ": " + why + ")"
	default:
		return "source: " + rel.Source
	}
}

func (r *run) unresolvedReason(t *target, mode Mode, cands []rules.Candidate, res []rules.Result, missing []int) string {
	var why string
	switch {
	case t.searched:
		why = fmt.Sprintf("no usable release found (%d targeted %s)", t.queries, plural(t.queries, "query", "queries"))
		if !t.next.IsZero() && t.next.After(r.now) {
			why += "; next search after " + t.next.Format(time.RFC3339)
		}
		if t.sourceDown {
			why += "; source failed"
		}
		if t.noBudget {
			why += "; query budget ran out"
		}
	case t.backedOff:
		why = fmt.Sprintf("searches backed off until %s after %d fruitless %s", t.next.Format(time.RFC3339),
			t.state.Attempts, plural(t.state.Attempts, "search", "searches"))
	case t.sourceDown:
		why = "not searched: source failed earlier in the run"
	case t.noBudget:
		why = "not searched: query budget exhausted"
	case mode&ModeBackfill == 0:
		why = "not covered by known releases or feeds; waiting for a backfill run"
	default:
		why = "no usable release found"
	}
	miss := map[int]bool{}
	for _, e := range missing {
		miss[e] = true
	}
	rejected, unmatched := 0, 0
	for i := range cands {
		if res[i].Accepted {
			if c := &cands[i]; c.Match.Identified && unmatchedNumbers(c) && slices.ContainsFunc(nameEpisodes(c), func(e int) bool { return miss[e] }) {
				unmatched++ // "Season 3 - 02" for a missing episode 2 of season 2
			}
			continue
		}
		eps, _ := episodesOf(&cands[i], t.series)
		for _, e := range eps {
			if miss[e] {
				rejected++
				break
			}
		}
	}
	if rejected > 0 {
		why += fmt.Sprintf(" (%d %s rejected by the rules)", rejected, plural(rejected, "release", "releases"))
	}
	if unmatched > 0 {
		why += fmt.Sprintf(" (%d %s identified without usable episode numbers)", unmatched, plural(unmatched, "release", "releases"))
	}
	return why
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
