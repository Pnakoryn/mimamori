// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// ownPolicy is the preset of a series' own list-progress override, "" when it has none.
func ownPolicy(global gates.Config, raw []byte) string {
	p, err := gates.ParsePatch(raw)
	if err != nil || p[string(gates.ListProgress)] == nil {
		return ""
	}
	cfg, err := global.Apply(p)
	if err != nil {
		return ""
	}
	return gates.PresetOf(cfg)
}

// computedViews is the result of seriesViews as the view cache keeps it.
type computedViews struct {
	stored  []store.Series
	views   []api.SeriesView
	results map[int64]*wanted.Result
}

// seriesList returns every series with its wanted episodes, and the wanted results by series
// id. Both come from the view cache and are shared: callers must not change them.
func (s *Server) seriesList(ctx context.Context) ([]api.SeriesView, map[int64]*wanted.Result, error) {
	c, err := s.seriesListByStatus(ctx)
	return c.views, c.results, err
}

// seriesListByStatus is seriesList for the series with one of the list statuses (all with
// none), with the stored series; cached like seriesList.
func (s *Server) seriesListByStatus(ctx context.Context, statuses ...string) (computedViews, error) {
	return cachedView(ctx, s, "series:"+strings.Join(statuses, ","), func(ctx context.Context) (computedViews, error) {
		series, err := s.o.Store.ListSeriesByListStatus(ctx, statuses...)
		if err != nil {
			return computedViews{}, err
		}
		views, results, err := s.seriesViews(ctx, series)
		return computedViews{stored: series, views: views, results: results}, err
	})
}

// seriesViews is seriesList for the given series only.
func (s *Server) seriesViews(ctx context.Context, series []store.Series) ([]api.SeriesView, map[int64]*wanted.Result, error) {
	st := s.o.Store
	overrides, err := st.ListSeriesGates(ctx)
	if err != nil {
		return nil, nil, err
	}
	global, _, err := s.globalGates(ctx)
	if err != nil {
		return nil, nil, err
	}
	results, err := s.calculator(ctx).Of(ctx, series)
	if err != nil {
		return nil, nil, err
	}
	all, err := st.ListExternalIDs(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids := map[int64][]store.ExternalID{}
	for _, e := range all {
		ids[e.SeriesID] = append(ids[e.SeriesID], e)
	}
	byID := make(map[int64]*wanted.Result, len(results))
	for i := range results {
		byID[results[i].SeriesID] = &results[i]
	}
	locks, err := st.GroupLocks(ctx)
	if err != nil {
		return nil, nil, err
	}
	var causes *api.Causes // loaded for the first locked series
	out := make([]api.SeriesView, 0, len(series))
	for _, sr := range series {
		v := api.NewSeriesView(sr, ownPolicy(global, overrides[sr.ID]), byID[sr.ID])
		v.SetIDs(ids[sr.ID])
		// Locked out is the group-lock cause (api.Causes.Of): only a locked series can have it.
		if res := byID[sr.ID]; res != nil && sr.Monitored && locks[sr.ID].Group != "" {
			if causes == nil {
				if causes, err = api.LoadCauses(ctx, st, s.now()); err != nil {
					return nil, nil, err
				}
			}
			c, err := causes.Of(ctx, *res)
			if err != nil {
				return nil, nil, err
			}
			v.LockedOut = c.LockedOut()
		}
		out = append(out, v)
	}
	return out, byID, nil
}

// Episode states of the grid.
const (
	epPresent     = "present"
	epInFlight    = "in_flight"   // queued, downloading or recently downloaded
	epWanted      = "wanted"      // aired and missing
	epSkipped     = "skipped"     // aired, but excluded by the policy or an unmonitored series
	epBlocked     = "blocked"     // the user blocked it: never downloaded, whatever the gates say
	epRemoved     = "removed"     // downloaded or on disk once, deleted by the user: not downloaded again
	epUnavailable = "unavailable" // not aired yet

	// whyReplacing is the why of an episode on disk with a pending replacement (state in_flight).
	whyReplacing wanted.Reason = "replacing"
)

// seriesDetail is the series as GET /api/series/{id} and its page show it.
func (s *Server) seriesDetail(r *http.Request, id int64) (*api.SeriesDetail, error) {
	ctx, st := r.Context(), s.o.Store
	sr, err := st.GetSeries(ctx, id)
	if err != nil {
		return nil, err
	}
	global, _, err := s.globalGates(ctx)
	if err != nil {
		return nil, err
	}
	_, own, err := s.seriesGates(ctx, id)
	if err != nil {
		return nil, err
	}
	res, err := s.calculator(ctx).Series(ctx, id)
	if err != nil {
		return nil, err
	}
	if own == nil {
		own = gates.Patch{}
	}
	d := &api.SeriesDetail{SeriesView: api.NewSeriesView(sr, ownPolicy(global, own.JSON()), &res), Notes: res.Notes,
		Uncertain: res.UncertainUpperBound, Titles: []api.TitleView{}, Groups: []string{}, Aliases: []string{},
		Gates: res.Gates, GateOverrides: own, Held: api.HeldViews(res),
		ArchivedAt: sr.ArchivedAt, ArchivePath: sr.ArchivePath}
	if s.effective(ctx).ArchiveRoot != "" {
		d.ArchiveNote = sr.ArchiveNote
	}
	ids, err := s.o.Store.ExternalIDsOf(ctx, id)
	if err != nil {
		return nil, err
	}
	d.SetIDs(ids)
	d.Lists = []api.ListEntryView{}
	les, err := s.o.Store.ListEntriesOf(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, e := range les {
		d.Lists = append(d.Lists, api.ListEntryView{Instance: e.Instance, Status: e.Status, Progress: e.Progress})
	}
	if d.Notes == nil {
		d.Notes = []string{}
	}
	titles, err := st.ListTitles(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, t := range titles {
		d.Titles = append(d.Titles, api.TitleView{Title: t.Title, Kind: string(t.Kind)})
		if t.Kind == store.TitleUser {
			d.Aliases = append(d.Aliases, t.Title)
		}
	}
	gs, err := st.ListGroupPriority(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range gs {
		if g.SeriesID == id {
			d.Groups = append(d.Groups, g.Group)
		}
	}
	if d.Pins, err = api.PinsOf(r.Context(), s.o.Store, id); err != nil {
		return nil, err
	}
	files, err := st.ListLocalFilesBySeries(ctx, id)
	if err != nil {
		return nil, err
	}
	grace, err := wanted.Grace(ctx, st)
	if err != nil {
		return nil, err
	}
	recs, err := ledger.Load(ctx, st, id)
	if err != nil {
		return nil, err
	}
	d.Grid = grid(sr, res, recs[id], files, grace)
	if (sr.Episodes == nil || *sr.Episodes <= 0) && len(res.Expected) > 0 {
		// No count: the grid stops at the last expected episode, but more may exist.
		d.MoreFrom = slices.Max(res.Expected) + 1
		d.ExpectedRanges = library.FormatRanges(res.Expected)
	}
	counts := map[string]int{}
	for _, e := range d.Grid {
		counts[e.State]++
	}
	causes, err := api.LoadCauses(ctx, st, s.now())
	if err != nil {
		return nil, err
	}
	if d.Cause, err = causes.Of(ctx, res); err != nil {
		return nil, err
	}
	d.LockedOut = d.Cause.LockedOut()
	d.Next = nextStep(d, counts, s.effective(ctx).EffectiveMode())
	if d.Removed, err = s.removedOf(ctx, id); err != nil {
		return nil, err
	}
	if d.LibraryProblems, err = s.problemsOf(ctx, id); err != nil {
		return nil, err
	}
	if d.Kept, d.Upgrades, err = s.upgradesOf(ctx, id); err != nil {
		return nil, err
	}
	m := sr.ShowMapping
	d.ShowTitle, d.ShowSeason, d.ShowEpOffset, d.ShowSource = m.Title, m.Season, m.EpOffset, m.Source
	return d, nil
}

// episodeFiles maps each whole episode to the library paths of the present files that cover
// it, counting the same episodes as the inventory (LocalFile.WholeEpisodes).
func episodeFiles(files []store.LocalFile) map[int][]string {
	out := map[int][]string{}
	for _, f := range files {
		for _, e := range f.WholeEpisodes() {
			out[e] = append(out[e], f.Path)
		}
	}
	return out
}

// whyWords says in words why an expected episode is not wanted.
func whyWords(ex wanted.Exclusion, grace time.Duration) string {
	if ex.Gate != "" && ex.Detail != "" {
		return ex.Detail
	}
	switch ex.Reason {
	case wanted.ReasonLocal:
		return "on disk"
	case whyReplacing:
		return "on disk; you asked for another release: the file is replaced once the new one is downloaded"
	case wanted.ReasonInFlight:
		return "downloading"
	case wanted.ReasonArchived:
		return fmt.Sprintf("downloaded %s; waits the %s grace period", ex.At.UTC().Format("2006-01-02 15:04 UTC"), graceText(grace))
	case wanted.ReasonAttention:
		return "the series needs attention before anything is planned"
	case wanted.ReasonUnmonitored:
		return "the series is not monitored"
	case wanted.ReasonAcquiredRemoved:
		return "removed from the library; not downloaded again"
	case wanted.ReasonWatched:
		return "already watched"
	case wanted.ReasonSkipped:
		return "skipped" // who skipped it is in the ledger record (userWords)
	case wanted.ReasonBlocked:
		return "blocked"
	case wanted.ReasonListStatus, wanted.ReasonFormat, wanted.ReasonListProgress, wanted.ReasonAirDate, wanted.ReasonLookAhead:
		// gate vetoes: the detail above, else the generic words below
	case wanted.ReasonUnavailable:
		return "not available"
	}
	if ex.Detail != "" {
		return ex.Detail
	}
	return "held back by " + string(ex.Reason)
}

// graceText prints a grace period like "48 h".
func graceText(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%d h", int(d/time.Hour))
	}
	return d.String()
}

// userWords says "skipped by you (reason)" or "blocked by you" for an episode a person
// skipped or blocked on the ledger; "" for anything else, system-set states included.
func userWords(ex wanted.Exclusion, rec store.EpisodeRecord) string {
	if ex.Gate != gates.Ledger || rec.Actor != ledger.ActorUser || string(rec.State) != string(ex.Reason) {
		return ""
	}
	var words string
	switch rec.State {
	case ledger.Skipped:
		words = "skipped by you"
	case ledger.Blocked:
		words = "blocked by you"
	default:
		return ""
	}
	if rec.Reason != "" {
		words += " (" + rec.Reason + ")"
	}
	return words
}

// pastExpected is the why and the words of an episode past the expected ones.
func pastExpected(sr store.Series, res wanted.Result) (string, string) {
	seen := "only episodes seen in releases are expected"
	if len(res.Expected) > 0 {
		seen = "only episodes seen in releases (" + library.FormatRanges(res.Expected) + ") are expected"
	}
	switch {
	case sr.Episodes != nil && *sr.Episodes > 0 && res.UpperBound == wanted.UpperBoundAiringUnknown:
		return api.WhyAiringUnknown, "not expected yet: AniList gives no next airing episode; " + seen
	case sr.Episodes != nil && *sr.Episodes > 0 && res.UpperBound == wanted.UpperBoundCancelled:
		return api.WhyCancelled, "not expected: cancelled; " + seen
	case res.UncertainUpperBound || sr.Episodes == nil:
		return api.WhyCountUnknown, "not expected yet: the episode count is unknown"
	default:
		return api.WhyNotAired, "not aired yet"
	}
}

// grid lays out episodes 1..N with their state, the reason each missing one is not wanted
// and the files of the present ones. recs are the series' ledger records by episode (may
// be nil): they say who skipped or blocked an episode.
func grid(sr store.Series, res wanted.Result, recs map[int]store.EpisodeRecord, files []store.LocalFile, grace time.Duration) []api.EpisodeView {
	state := map[int]string{}
	why := map[int]wanted.Exclusion{}
	excl := map[int]wanted.Exclusion{}
	for _, e := range res.Expected {
		state[e] = epSkipped
	}
	for _, ex := range res.Excluded {
		excl[ex.Episode] = ex
		switch ex.Reason {
		case wanted.ReasonLocal:
			state[ex.Episode] = epPresent
		case wanted.ReasonInFlight, wanted.ReasonArchived:
			state[ex.Episode] = epInFlight
		case wanted.ReasonAcquiredRemoved:
			state[ex.Episode] = epRemoved
		case wanted.ReasonBlocked:
			state[ex.Episode] = epBlocked
		default:
			// Other reasons keep the episode's state.
		}
		if ex.Gate != "" {
			why[ex.Episode] = ex
		}
	}
	for _, e := range res.Wanted {
		state[e] = epWanted
	}
	// A replacement the user asked for is on its way while the file stays on disk.
	for _, e := range res.Replace {
		state[e] = epInFlight
		excl[e] = wanted.Exclusion{Episode: e, Reason: whyReplacing}
	}
	n := 0
	if sr.Episodes != nil {
		n = *sr.Episodes
	}
	for e := range state {
		n = max(n, e)
	}
	byEp := episodeFiles(files)
	out := make([]api.EpisodeView, 0, n)
	for e := 1; e <= n; e++ {
		st, ok := state[e]
		if !ok {
			st = epUnavailable
		}
		v := api.EpisodeView{Episode: e, State: st, Requested: st == epWanted && slices.Contains(res.Requested, e)}
		if ex, ok := why[e]; ok && (st == epSkipped || st == epBlocked) {
			v.Gate = string(ex.Gate)
		}
		switch ex, isExcl := excl[e]; {
		case isExcl:
			v.Why, v.Reason = string(ex.Reason), whyWords(ex, grace)
			if w := userWords(ex, recs[e]); w != "" {
				v.Reason = w
			}
		case !ok:
			v.Why, v.Reason = pastExpected(sr, res)
		}
		if st == epPresent || excl[e].Reason == whyReplacing {
			v.Files = byEp[e]
		}
		out = append(out, v)
	}
	return out
}

// patchSeries changes the fields of PATCH /api/series/{id} that p sets, after checking all of them.
func (s *Server) patchSeries(ctx context.Context, id int64, p api.SeriesPatch) error {
	st := s.o.Store
	sr, err := st.GetSeries(ctx, id)
	if err != nil {
		return err
	}
	// Validate everything before changing anything.
	var folder *string
	if p.FolderPath != nil && *p.FolderPath != "" {
		clean, err := cleanFolder(*p.FolderPath)
		if err != nil {
			return err
		}
		folder = &clean
	}
	var gatesNext gates.Patch
	gatesChanged := p.Policy != nil || p.Gates.Set || p.Download != nil
	if gatesChanged {
		_, cur, err := s.seriesGates(ctx, id)
		if err != nil {
			return err
		}
		if p.Gates.Set {
			change, null, err := p.Gates.Parse("gates")
			if err != nil {
				return err
			}
			if null {
				cur = nil
			} else {
				if err := gates.CheckSeries(change); err != nil {
					return badRequest("%v", err)
				}
				if _, err := gates.Default().Apply(change); err != nil {
					return badRequest("gates: %v", err)
				}
				cur = gates.Merge(cur, change)
			}
		}
		if p.Policy != nil {
			change, err := presetChange(*p.Policy)
			if err != nil {
				return err
			}
			cur = gates.Merge(cur, change)
		}
		if p.Download != nil {
			change, err := gates.SeriesChoicePatch(*p.Download)
			if err != nil {
				return badRequest("download: %v", err)
			}
			cur = gates.Merge(cur, change)
		}
		if err := gates.CheckSeries(cur); err != nil {
			return badRequest("%v", err)
		}
		global, _, err := s.globalGates(ctx)
		if err != nil {
			return err
		}
		if _, err := global.Apply(cur); err != nil {
			return badRequest("gates: %v", err)
		}
		gatesNext = cur
	}
	if p.Groups != nil {
		for _, g := range *p.Groups {
			if strings.TrimSpace(g) == "" {
				return badRequest("groups: empty group name")
			}
		}
	}
	newFolder, locked := sr.FolderPath, sr.FolderLocked
	if p.FolderPath != nil {
		newFolder = folder
	}
	if p.FolderLocked != nil {
		locked = *p.FolderLocked
	}
	if locked && newFolder == nil {
		return badRequest("folder_locked needs a folder_path")
	}

	if p.Monitored != nil {
		if err := st.SetSeriesMonitored(ctx, id, *p.Monitored); err != nil {
			return err
		}
	}
	if p.FolderPath != nil || p.FolderLocked != nil {
		if err := st.SetSeriesFolder(ctx, id, newFolder, locked); err != nil {
			return err
		}
	}
	if gatesChanged {
		if err := s.saveSeriesGates(ctx, id, gatesNext); err != nil {
			return err
		}
	}
	if p.Groups != nil {
		if err := st.WithTx(ctx, func(tx *store.Tx) error {
			return tx.ReplaceGroupPriority(ctx, id, *p.Groups)
		}); err != nil {
			return err
		}
	}
	return nil
}

// cleanFolder checks a library-relative folder path.
func cleanFolder(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':') {
		return "", badRequest("folder_path %q must be relative to the library root", p)
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", badRequest("folder_path %q is not inside the library root", p)
	}
	return c, nil
}
