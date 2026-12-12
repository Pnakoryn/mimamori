// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The ignore controls (docs/DESIGN.md §4.2.10) are the user's decisions on the episode
// ledger: skip (not wanted), block (never downloaded, whatever the gates say) and the
// inverse "download again". They are the same transitions that removed episodes and
// rejected picks use; there is no state of their own. A season is its own series (an
// AniList entry), a franchise's specials are the series of the formats SPECIAL, OVA and
// MOVIE, so "a season" is a whole-series action and "specials" a selection by format.

// specialFormats are the AniList formats of the "specials" selection.
var specialFormats = []string{"SPECIAL", "OVA", "MOVIE"}

// knownFormats are the AniList media formats a bulk request may select by.
var knownFormats = []string{"TV", "TV_SHORT", "MOVIE", "SPECIAL", "OVA", "ONA", "MUSIC"}

// ignoreTitle is the display title of a series.
func ignoreTitle(sr store.Series) string {
	return api.DisplayTitle(api.NewSeriesView(sr, "", nil))
}

// resolveIgnore works out what an action does to a series without changing anything.
func (s *Server) resolveIgnore(ctx context.Context, action string, sr store.Series, sel api.Selector) (api.IgnoreEffect, error) {
	eff, err := s.resolveEpisodes(ctx, action, sr, sel)
	if err != nil || action != api.ActRedownload {
		return eff, err
	}
	reqs, err := s.nothingRequests(ctx, eff, sel)
	if err == nil && len(reqs) > 0 {
		err = conflict("%s", nothingMsg(eff.Title))
	}
	return eff, err
}

// nothingRefusal starts the error of "download again" on a series set to "Nothing"; the
// series page recognises it to offer the series' download choice.
const nothingRefusal = "set to download nothing"

// nothingMsg is the refusal of "download again" that would request an episode of a series
// set to "Nothing".
func nothingMsg(title string) string {
	return fmt.Sprintf("%s is %s, so download again would get nothing. Change \"Download for this series\" to get its episodes.",
		title, nothingRefusal)
}

// nothingRequests are the episodes of eff that "download again" would request although the
// series is set to "Nothing": that choice wins over an explicit request, so the
// request would get nothing. Undoing a skip or a reject only returns episodes to plain
// missing and stays allowed. A replacement requests every episode. Nil for any other series.
func (s *Server) nothingRequests(ctx context.Context, eff api.IgnoreEffect, sel api.Selector) ([]int, error) {
	cfg, _, err := s.seriesGates(ctx, eff.SeriesID)
	if err != nil || !cfg.DownloadsNothing() {
		return nil, err
	}
	if sel.Replace || sel.Request {
		return eff.Episodes, nil
	}
	recs, err := ledger.Load(ctx, s.o.Store, eff.SeriesID)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, ep := range eff.Episodes {
		if recs[eff.SeriesID][ep].State != ledger.Skipped {
			out = append(out, ep)
		}
	}
	return out, nil
}

// resolveEpisodes is resolveIgnore without the check of the series' download choice.
func (s *Server) resolveEpisodes(ctx context.Context, action string, sr store.Series, sel api.Selector) (api.IgnoreEffect, error) {
	eff := api.IgnoreEffect{SeriesID: sr.ID, Title: ignoreTitle(sr), Series: sr}
	explicit, err := sel.Explicit()
	if err != nil {
		return eff, err
	}
	switch {
	case sel.Replace && action != api.ActRedownload:
		return eff, badRequest("replace goes with download again only")
	case sel.Replace && sel.All:
		return eff, badRequest("replace takes episode numbers, not all")
	case sel.All && len(explicit) > 0:
		return eff, badRequest("give either all or episodes, not both")
	case !sel.All && len(explicit) == 0:
		return eff, badRequest("episodes: give episode numbers, a range, or all")
	case !sel.All:
		// An unknown length (0) accepts any number, as the episode count may not be out yet.
		if n := sr.Episodes; n != nil && *n > 0 && slices.Max(explicit) > *n {
			return eff, badRequest("%s has %d episodes; episode %d does not exist", eff.Title, *n, slices.Max(explicit))
		}
		eff.Episodes = explicit
		return eff, nil
	}
	// A whole series: every known episode that the action changes.
	res, err := s.calculator(ctx).Series(ctx, sr.ID)
	if err != nil {
		return eff, err
	}
	n := len(grid(sr, res, nil, nil, wanted.DefaultGrace))
	if n == 0 {
		return eff, badRequest("%s: no episodes known yet", eff.Title)
	}
	recs, err := ledger.Load(ctx, s.o.Store, sr.ID)
	if err != nil {
		return eff, err
	}
	have := map[int]bool{} // on disk or on its way, whatever the ledger has caught up with
	for _, ex := range res.Excluded {
		if ex.Reason == wanted.ReasonLocal || ex.Reason == wanted.ReasonInFlight {
			have[ex.Episode] = true
		}
	}
	for ep := 1; ep <= n; ep++ {
		st := recs[sr.ID][ep].State
		if have[ep] && action != api.ActRedownload {
			continue
		}
		switch action {
		case api.ActRedownload:
			if ledger.Excludes(st) {
				eff.Episodes = append(eff.Episodes, ep)
			}
		case api.ActSkip: // what is on disk or on its way is not "to be downloaded"; a block stays
			if st != ledger.OnDisk && st != ledger.Upgrading && st != ledger.Downloading && st != ledger.Skipped && st != ledger.Blocked {
				eff.Episodes = append(eff.Episodes, ep)
			}
		case api.ActBlock:
			if st != ledger.OnDisk && st != ledger.Upgrading && st != ledger.Downloading && st != ledger.Blocked {
				eff.Episodes = append(eff.Episodes, ep)
			}
		}
	}
	// Episodes that air later are not in the ledger yet: stop monitoring the series so they
	// stay out too, and start again with "download again".
	open := sr.Episodes == nil || *sr.Episodes <= 0 || sr.AiringStatus == "RELEASING" || sr.AiringStatus == "NOT_YET_RELEASED"
	switch {
	case action != api.ActRedownload && open && sr.Monitored:
		off := false
		eff.Monitor = &off
		eff.Notes = append(eff.Notes, "The series is still airing or its length is unknown: it is no longer monitored, so episodes that air later stay out too.")
	case action == api.ActRedownload && !sr.Monitored:
		on := true
		eff.Monitor = &on
		eff.Notes = append(eff.Notes, "The series is monitored again.")
	}
	return eff, nil
}

// applyIgnore makes an action's effect on the ledger (and, for a whole open-ended series,
// on the monitored flag).
func (s *Server) applyIgnore(ctx context.Context, action string, eff *api.IgnoreEffect, sel api.Selector) error {
	st, now := s.o.Store, s.now()
	reason := strings.TrimSpace(sel.Reason)
	var err error
	switch action {
	case api.ActSkip:
		if reason == "" {
			reason = "skipped in the web UI"
		}
		_, err = ledger.Skip(ctx, st, eff.SeriesID, eff.Episodes, reason, now)
	case api.ActBlock:
		if reason == "" {
			reason = "blocked in the web UI"
		}
		_, err = ledger.Block(ctx, st, eff.SeriesID, eff.Episodes, reason, now)
	default:
		// Nothing is downloaded while an episode's file exists: a named episode on disk is
		// refused unless a replacement is asked for; a whole season leaves it out.
		disk, derr := s.onDisk(ctx, eff.SeriesID, eff.Episodes)
		if derr != nil {
			return derr
		}
		if len(disk) > 0 && !sel.Replace && !sel.All {
			return conflict("%s Send \"replace\": true to replace it with another release; the file is deleted once the new one is there.",
				onDiskSentence(diskEpisodes(disk)))
		}
		if sel.Replace && len(disk) > 0 {
			if err := s.requestReplacements(ctx, eff.Series, disk, now); err != nil {
				return err
			}
			eff.Replaced = diskEpisodes(disk)
			// The request is the user's later word: an episode they skipped or blocked
			// before becomes wanted, or the replacement would never be looked for.
			var lift []int
			for _, d := range disk {
				if d.Rec.State == ledger.Skipped || d.Rec.State == ledger.Blocked {
					lift = append(lift, d.Episode)
				}
			}
			if len(lift) > 0 {
				if err := s.askAgain(ctx, eff.SeriesID, lift, sel.Request, reason, now); err != nil {
					return err
				}
			}
		}
		eff.Episodes = slices.DeleteFunc(eff.Episodes, func(e int) bool { return slices.Contains(diskEpisodes(disk), e) })
		if len(eff.Episodes) > 0 {
			err = s.askAgain(ctx, eff.SeriesID, eff.Episodes, sel.Request, reason, now)
		}
	}
	if err != nil {
		if errors.Is(err, ledger.ErrNotAllowed) {
			return conflict("%v", err)
		}
		return err
	}
	if action == api.ActSkip || action == api.ActBlock {
		// A skipped or blocked episode is not replaced: its pending replacement ends, and so
		// does a replacement that is downloading or waits for approval.
		for _, ep := range eff.Episodes {
			if err := st.EndReplacement(ctx, eff.SeriesID, ep); err != nil {
				return err
			}
		}
		if err := s.cancelUpgrades(ctx, eff, reason); err != nil {
			return err
		}
	}
	if eff.Monitor != nil {
		if err := st.SetSeriesMonitored(ctx, eff.SeriesID, *eff.Monitor); err != nil {
			return err
		}
	}
	eff.Count, eff.Ranges = len(eff.Episodes), library.FormatRanges(eff.Episodes)
	return nil
}

// askAgain is the ledger side of "download again": a skipped or rejected episode
// returns to plain missing, so the series' download choice and the gates apply to it; any
// other episode becomes an explicit request, wanted whatever the gates say. reason is the
// user's ("" for a default that says which of the two happened). With request (the fetch
// button) a skipped episode becomes a request too.
func (s *Server) askAgain(ctx context.Context, seriesID int64, eps []int, request bool, reason string, now time.Time) error {
	recs, err := ledger.Load(ctx, s.o.Store, seriesID)
	if err != nil {
		return err
	}
	var undo, ask []int
	for _, ep := range eps {
		if !request && recs[seriesID][ep].State == ledger.Skipped {
			undo = append(undo, ep)
		} else {
			ask = append(ask, ep)
		}
	}
	if len(undo) > 0 {
		if _, err := ledger.Unskip(ctx, s.o.Store, seriesID, undo, cmp.Or(reason, "skip undone in the web UI"), now); err != nil {
			return err
		}
	}
	if len(ask) > 0 {
		_, err = ledger.Request(ctx, s.o.Store, seriesID, ask, cmp.Or(reason, "download again, requested in the web UI"), now)
	}
	return err
}

// confirmNeeded is the error of a whole-series action that was not confirmed.
func confirmNeeded(action string, effs []api.IgnoreEffect) error {
	n := 0
	for _, e := range effs {
		n += len(e.Episodes)
	}
	return badRequest("confirmation required: %s would change %d episodes of %d series; send \"confirm\": true",
		action, n, len(effs))
}

// ignoreOne resolves and applies an action to one series.
func (s *Server) ignoreOne(ctx context.Context, action string, id int64, sel api.Selector) (api.IgnoreEffect, error) {
	sr, err := s.o.Store.GetSeries(ctx, id)
	if err != nil {
		return api.IgnoreEffect{}, err
	}
	eff, err := s.resolveIgnore(ctx, action, sr, sel)
	if err != nil {
		return eff, err
	}
	if sel.All && !sel.Confirm {
		return eff, confirmNeeded(action, []api.IgnoreEffect{eff})
	}
	return eff, s.applyIgnore(ctx, action, &eff, sel)
}

// bulkSelect lists the series a bulk request names.
func (s *Server) bulkSelect(ctx context.Context, b api.BulkBody) ([]store.Series, error) {
	formats := slices.Clone(b.Formats)
	if b.Specials {
		formats = append(formats, specialFormats...)
	}
	for i, f := range formats {
		formats[i] = strings.ToUpper(strings.TrimSpace(f))
		if !slices.Contains(knownFormats, formats[i]) {
			return nil, badRequest("formats: %q is not one of %s", f, strings.Join(knownFormats, ", "))
		}
	}
	if len(b.SeriesIDs) == 0 && len(formats) == 0 {
		return nil, badRequest("give series_ids, formats or specials")
	}
	all, err := s.o.Store.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.Series
	for _, sr := range all {
		if slices.Contains(b.SeriesIDs, sr.ID) || slices.Contains(formats, strings.ToUpper(sr.Format)) {
			out = append(out, sr)
		}
	}
	for _, id := range b.SeriesIDs {
		if !slices.ContainsFunc(out, func(sr store.Series) bool { return sr.ID == id }) {
			return nil, fmt.Errorf("series %d: %w", id, store.ErrNotFound)
		}
	}
	if len(out) == 0 {
		return nil, badRequest("no series match")
	}
	return out, nil
}

// bulkResolve resolves a whole-series action for each selected series; series it would not
// change are left out.
func (s *Server) bulkResolve(ctx context.Context, action string, b api.BulkBody) ([]api.IgnoreEffect, api.Selector, error) {
	sel := api.Selector{All: true, Reason: b.Reason, Confirm: b.Confirm}
	series, err := s.bulkSelect(ctx, b)
	if err != nil {
		return nil, sel, err
	}
	var effs []api.IgnoreEffect
	for _, sr := range series {
		eff, err := s.resolveEpisodes(ctx, action, sr, sel)
		var he *route.HTTPError
		if errors.As(err, &he) && he.Status == http.StatusBadRequest && strings.Contains(he.Msg, "no episodes known") {
			continue // nothing known of it yet: nothing to do
		}
		if err != nil {
			return nil, sel, err
		}
		if action == api.ActRedownload {
			// A series set to "Nothing" would get nothing of a request: it keeps those
			// episodes and the rest of the selection goes ahead.
			reqs, err := s.nothingRequests(ctx, eff, sel)
			if err != nil {
				return nil, sel, err
			}
			if len(reqs) > 0 {
				eff.Episodes = slices.DeleteFunc(eff.Episodes, func(ep int) bool { return slices.Contains(reqs, ep) })
				if len(eff.Episodes) == 0 {
					continue
				}
				eff.Notes = append(eff.Notes, fmt.Sprintf("%s is %s: episodes %s stay as they are.", eff.Title, nothingRefusal, library.FormatRanges(reqs)))
			}
		}
		if len(eff.Episodes) > 0 || eff.Monitor != nil {
			effs = append(effs, eff)
		}
	}
	return effs, sel, nil
}

// ignoreBulk resolves a bulk action and, when it is confirmed, applies it.
func (s *Server) ignoreBulk(ctx context.Context, action string, b api.BulkBody) (*api.BulkResult, error) {
	effs, sel, err := s.bulkResolve(ctx, action, b)
	if err != nil {
		return nil, err
	}
	if !b.Confirm {
		return nil, confirmNeeded(action, effs)
	}
	out := &api.BulkResult{Series: []api.IgnoreEffect{}}
	for i := range effs {
		if err := s.applyIgnore(ctx, action, &effs[i], sel); err != nil {
			return nil, err
		}
		out.Changed += effs[i].Count
		out.Series = append(out.Series, effs[i])
	}
	return out, nil
}

// requestAgain is "download again" for an explicit list of episodes of one series; request
// makes skipped episodes requests too (api.Selector.Request).
func (s *Server) requestAgain(ctx context.Context, id int64, eps []int, request bool) error {
	if len(eps) == 0 || len(eps) > api.MaxRedownload {
		return badRequest("episodes: give between 1 and %d episode numbers", api.MaxRedownload)
	}
	_, err := s.ignoreOne(ctx, api.ActRedownload, id, api.Selector{Episodes: eps, Request: request})
	return err
}
