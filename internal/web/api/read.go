// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The read routes that the MCP read tools (internal/web/mcp) share with the API
// (docs/adr/0005-agent-access.md §8.2): catalog search, wanted, calendar and Explain. The
// lists are paged: limit (default 20, at most 100) and an opaque cursor.

const (
	// calendarMaxSpan is the longest window the calendar answers.
	calendarMaxSpan = 6 * 7 * 24 * time.Hour
	// CalendarMaxYears is how far from today a calendar window may reach, either way.
	CalendarMaxYears = 5
)

// pageParams reads limit and cursor from the query.
func pageParams(r *http.Request) (limit int, cursor string, err error) {
	if limit, err = QueryInt(r, "limit", 0); err != nil {
		return 0, "", err
	}
	return limit, r.URL.Query().Get("cursor"), nil
}

// --- catalog search ---

// CatalogSearch searches the first metadata provider that can search. It reaches an
// outside system.
func (a *API) CatalogSearch(ctx context.Context, q string) ([]follow.CatalogResult, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, badRequest("q: give a title to search for")
	}
	var cat metadata.Searcher
	if a.Syncer != nil {
		for _, mp := range a.Syncer.Metadata {
			if sr, ok := mp.(metadata.Searcher); ok {
				cat = sr
				break
			}
		}
	}
	if cat == nil {
		return nil, &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "no metadata provider that can search is configured"}
	}
	found, err := cat.Search(ctx, q)
	if err != nil {
		return nil, &route.HTTPError{Status: http.StatusBadGateway, Msg: "the catalog search failed: " + err.Error()}
	}
	out := make([]follow.CatalogResult, 0, len(found))
	for _, m := range found {
		res := follow.CatalogResult{Title: MediaTitle(m), Format: string(m.Format), SeasonYear: m.Year, Episodes: m.Episodes,
			AiringStatus: string(m.Status), FollowedBy: []string{}}
		for _, t := range m.Titles {
			if t.Kind == metadata.TitleEnglish {
				res.TitleEnglish = t.Text
				break
			}
		}
		if id, ok := m.IDs.Get(provider.NSAniList); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				res.AniListID = &n
			}
		}
		for _, id := range m.IDs {
			sid, err := a.Store.SeriesOfExternalID(ctx, string(id.Namespace), id.ID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			res.InLibrary = &sid
			break
		}
		if res.InLibrary != nil {
			les, err := a.Store.ListEntriesOf(ctx, *res.InLibrary)
			if err != nil {
				return nil, err
			}
			for _, e := range les {
				res.FollowedBy = append(res.FollowedBy, e.Instance)
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// GetCatalogSearch is GET /api/catalog/search?q=.
func (a *API) GetCatalogSearch(w http.ResponseWriter, r *http.Request) error {
	limit, cursor, err := pageParams(r)
	if err != nil {
		return err
	}
	all, err := a.CatalogSearch(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	p, err := route.Paginate(all, limit, cursor)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, p)
	return nil
}

// --- wanted ---

// WantedList lists the series with wanted or held episodes, by title; seriesID narrows it
// to one series.
func (a *API) WantedList(ctx context.Context, seriesID int64) ([]wanted.Item, error) {
	titles, err := SeriesTitles(ctx, a.Store)
	if err != nil {
		return nil, err
	}
	var results []wanted.Result
	if seriesID != 0 {
		if _, ok := titles[seriesID]; !ok {
			return nil, &route.HTTPError{Status: http.StatusNotFound, Msg: "series not found"}
		}
		res, err := a.Wanted(ctx).Series(ctx, seriesID)
		if err != nil {
			return nil, err
		}
		results = []wanted.Result{res}
	} else if results, err = a.Wanted(ctx).All(ctx); err != nil {
		return nil, err
	}
	causes, err := LoadCauses(ctx, a.Store, a.Now())
	if err != nil {
		return nil, err
	}
	out := []wanted.Item{}
	for _, res := range results {
		held := []wanted.Held{}
		for _, h := range HeldViews(res) {
			held = append(held, wanted.Held{Gate: string(h.Gate), Reason: h.Reason, Ranges: h.Ranges})
		}
		cause, err := causes.Of(ctx, res)
		if err != nil {
			return nil, err
		}
		if h, ok := cause.Held(); ok {
			held = append(held, h)
		}
		if len(res.Wanted) == 0 && len(held) == 0 {
			continue
		}
		out = append(out, wanted.Item{SeriesID: res.SeriesID, Series: titles[res.SeriesID], Episodes: len(res.Wanted),
			Ranges: res.WantedRanges(), Held: held})
	}
	slices.SortStableFunc(out, func(a, b wanted.Item) int {
		return strings.Compare(strings.ToLower(a.Series), strings.ToLower(b.Series))
	})
	return out, nil
}

// querySeriesID reads an optional series id; 0 is none.
func querySeriesID(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("%s: %q is not a valid id", name, v)
	}
	return id, nil
}

// GetWanted is GET /api/wanted?series=&limit=&cursor=.
func (a *API) GetWanted(w http.ResponseWriter, r *http.Request) error {
	id, err := querySeriesID(r, "series")
	if err != nil {
		return err
	}
	limit, cursor, err := pageParams(r)
	if err != nil {
		return err
	}
	all, err := a.WantedList(r.Context(), id)
	if err != nil {
		return err
	}
	p, err := route.Paginate(all, limit, cursor)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, p)
	return nil
}

// --- calendar ---

// parseCalendarTime reads a day (YYYY-MM-DD) or an RFC 3339 time; a day is its start, or
// with endOfDay its last second (the window's "to" is the last day).
func parseCalendarTime(name, v string, endOfDay bool) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if endOfDay {
			t = t.Add(24*time.Hour - time.Second)
		}
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, badRequest("%s: %q is not a day (YYYY-MM-DD) or an RFC 3339 time", name, v)
}

// calendarWindow resolves from and to (either may be empty) to the window, which is at
// most calendarMaxSpan long.
func (a *API) calendarWindow(fromS, toS string) (from, to time.Time, err error) {
	now := a.Now().UTC()
	from, to = now.Add(-24*time.Hour), now.Add(7*24*time.Hour)
	if fromS != "" {
		if from, err = parseCalendarTime("from", fromS, false); err != nil {
			return
		}
		if toS == "" {
			to = from.Add(8 * 24 * time.Hour)
		}
	}
	if toS != "" {
		if to, err = parseCalendarTime("to", toS, true); err != nil {
			return
		}
		if fromS == "" {
			from = to.Add(-8 * 24 * time.Hour)
		}
	}
	if to.Before(from) {
		return from, to, badRequest("to is before from")
	}
	lo, hi := now.AddDate(-CalendarMaxYears, 0, 0), now.AddDate(CalendarMaxYears, 0, 0)
	if from.Before(lo) || to.After(hi) {
		return from, to, badRequest("the calendar covers %d years either side of today", CalendarMaxYears)
	}
	span := to.Sub(from)
	if toIsDay(toS) {
		span -= 24*time.Hour - time.Second // a day "to" ends at 23:59:59: measure to its start
	}
	if span > calendarMaxSpan {
		return from, to, badRequest("the window from %s to %s is longer than 6 weeks", from.Format(time.DateOnly), to.Format(time.DateOnly))
	}
	return from, to, nil
}

// toIsDay reports whether v is a day (YYYY-MM-DD) rather than an RFC 3339 time.
func toIsDay(v string) bool {
	_, err := time.Parse(time.DateOnly, v)
	return err == nil
}

// CalendarList lists the episodes of the monitored series in the window.
func (a *API) CalendarList(ctx context.Context, fromS, toS string) ([]ledger.CalendarItem, error) {
	from, to, err := a.calendarWindow(fromS, toS)
	if err != nil {
		return nil, err
	}
	return a.Backend.Calendar(ctx, from, to)
}

// GetCalendar is GET /api/calendar?from=&to=&limit=&cursor=.
func (a *API) GetCalendar(w http.ResponseWriter, r *http.Request) error {
	limit, cursor, err := pageParams(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	all, err := a.CalendarList(r.Context(), q.Get("from"), q.Get("to"))
	if err != nil {
		return err
	}
	p, err := route.Paginate(all, limit, cursor)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, p)
	return nil
}

// --- Explain ---

// episodeWords says an episode's ledger state in the product's words.
func episodeWords(state string) string {
	if state == "acquired_removed" {
		return gates.RemovedWords
	}
	return strings.ReplaceAll(state, "_", " ")
}

// gateWords says a gate veto in the product's words.
func gateWords(ex wanted.Exclusion) string {
	if ex.Detail != "" {
		return ex.Detail
	}
	return strings.ReplaceAll(string(ex.Reason), "_", " ")
}

var rankedRe = regexp.MustCompile(`^ranked (\d+)\w\w of `)

// decisionRank is the rank the planner gave a release ("ranked 2nd of 5"); a large number
// when it gave none.
func decisionRank(d store.Decision) int {
	for _, r := range d.Reasons {
		if m := rankedRe.FindStringSubmatch(r); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return math.MaxInt
}

// Explain answers why an episode, or a release, was or was not picked. episode 0 is the
// series as a whole; infohash narrows the decisions to one release. The decisions are those
// about releases that cover the episode, the picked one first, then by rank, paged by limit
// and cursor.
func (a *API) Explain(ctx context.Context, seriesID int64, episode int, infohash string, limit int, cursor string) (*ledger.Explanation, error) {
	return a.explain(ctx, seriesID, episode, infohash, limit, cursor, true)
}

// ExplainState is Explain without the decision log: the cause, the state and the gates. The
// pages use it; the log is searched on demand.
func (a *API) ExplainState(ctx context.Context, seriesID int64, episode int) (*ledger.Explanation, error) {
	return a.explain(ctx, seriesID, episode, "", 0, "", false)
}

func (a *API) explain(ctx context.Context, seriesID int64, episode int, infohash string, limit int, cursor string, withLog bool) (*ledger.Explanation, error) {
	st := a.Store
	sr, err := st.GetSeries(ctx, seriesID)
	if err != nil {
		return nil, route.NotFound(err, "series")
	}
	b := &ledger.Explanation{SeriesID: seriesID, Episode: episode, Gates: []ledger.ExplainGate{}, Decisions: []ledger.ExplainDecision{},
		Series: DisplayTitle(SeriesView{TitleRomaji: sr.TitleRomaji, TitleEnglish: sr.TitleEnglish, TitleNative: sr.TitleNative})}
	res, err := a.Wanted(ctx).Series(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	causes, err := LoadCauses(ctx, st, a.Now())
	if err != nil {
		return nil, err
	}
	var sentences []string
	onDisk := false // the episode is in the library: no search looks for it
	if episode > 0 {
		// The cause names itself first, when it concerns this episode.
		cause, err := causes.OfEpisode(ctx, res, episode)
		if err != nil {
			return nil, err
		}
		concerned := cause != nil
		if concerned {
			sentences = append(sentences, cause.AgentText()) // the summary is what an agent reads
		}
		states, err := ledger.Load(ctx, st, seriesID)
		if err != nil {
			return nil, err
		}
		b.State = "none"
		rec, hasRec := states[seriesID][episode]
		if hasRec {
			b.State = string(rec.State)
		}
		if hasRec {
			sentences = append(sentences, fmt.Sprintf("Episode %d is %s.", episode, episodeWords(b.State)))
			if rec.Reason != "" && rec.Actor == ledger.ActorUser {
				sentences[len(sentences)-1] += " Last change: " + rec.Reason + "."
			}
		}
		switch {
		case slices.Contains(res.Wanted, episode):
			if !concerned {
				sentences = append(sentences, "It is wanted: the next check looks for it.")
			}
		default:
			for _, ex := range res.Excluded {
				if ex.Episode != episode {
					continue
				}
				g := ledger.ExplainGate{Gate: string(ex.Gate), Reason: gateWords(ex)}
				b.Gates = append(b.Gates, g)
				switch {
				case concerned && (cause.Kind == CauseNothing || cause.Kind == CauseOnlyNew):
					// the cause said it
				case ex.Reason == wanted.ReasonLocal:
					onDisk = true
					sentences = append(sentences, "It is on disk, so nothing is searched for it.")
				case ex.Gate != "" && ex.Gate != gates.Ledger:
					sentences = append(sentences, fmt.Sprintf("It is held back by the %s gate: %s.", ex.Gate, g.Reason))
				default:
					sentences = append(sentences, "It is not wanted: "+g.Reason+".")
				}
			}
			if len(b.Gates) == 0 && !slices.Contains(res.Expected, episode) {
				sentences = append(sentences, "It has not aired yet, or is beyond the episode count, so nothing looks for it.")
			}
		}
	} else {
		cause, err := causes.Of(ctx, res)
		if err != nil {
			return nil, err
		}
		if cause != nil {
			sentences = append(sentences, cause.AgentText())
		}
		sentences = append(sentences, fmt.Sprintf("%d wanted episode(s) (%s).", len(res.Wanted), res.WantedRanges()))
		for _, h := range HeldViews(res) {
			b.Gates = append(b.Gates, ledger.ExplainGate{Gate: string(h.Gate), Reason: h.Reason + " (" + h.Ranges + ")"})
		}
	}
	if !withLog {
		b.Summary = strings.Join(sentences, " ")
		return b, nil
	}
	var ds []store.Decision
	switch {
	case infohash != "":
		ds, err = st.ListReleaseDecisions(ctx, strings.ToLower(infohash))
	case episode > 0:
		ds, err = st.ListEpisodeDecisions(ctx, seriesID, episode)
	default:
		ds, err = st.ListSeriesDecisions(ctx, seriesID, 0)
	}
	if err != nil {
		return nil, err
	}
	var kept []store.Decision
	for _, d := range ds {
		if d.SeriesID != nil && *d.SeriesID == seriesID {
			kept = append(kept, d)
		}
	}
	slices.SortStableFunc(kept, func(x, y store.Decision) int {
		px, py := x.Verdict == store.VerdictPicked, y.Verdict == store.VerdictPicked
		switch {
		case px != py && px:
			return -1
		case px != py:
			return 1
		}
		return cmp.Compare(decisionRank(x), decisionRank(y))
	})
	page, err := route.Paginate(kept, limit, cursor)
	if err != nil {
		return nil, err
	}
	b.TotalDecisions, b.NextCursor = page.Total, page.NextCursor
	for _, d := range page.Items {
		x := ledger.ExplainDecision{RunID: d.RunID, InfoHash: d.InfoHash, Verdict: d.Verdict, Reasons: nonNilStrings(d.Reasons)}
		if rel, err := st.GetRelease(ctx, d.InfoHash); err == nil {
			x.Release = rel.Title
		}
		b.Decisions = append(b.Decisions, x)
	}
	switch {
	case len(kept) == 0 && onDisk:
		// No search runs for an episode on disk; the missing decision says nothing.
	case len(kept) == 0 && episode > 0:
		sentences = append(sentences, "No decision about a release for this episode is on record (the log keeps the last 2 days): no search has found a release for it lately, or none has run yet.")
	case len(kept) == 0:
		sentences = append(sentences, "No decision about a release is on record (the log keeps the last 2 days): the last search found no release for it, or none has run yet.")
	case b.Decisions[0].Verdict == store.VerdictPicked:
		// The release by its info hash: its title is the uploader's, it stays in decisions.
		sentences = append(sentences, fmt.Sprintf("The release picked (run %d) is %s.", b.Decisions[0].RunID, b.Decisions[0].InfoHash))
	default:
		sentences = append(sentences, fmt.Sprintf("No release was picked; the best candidate (run %d) was %s: %s.", b.Decisions[0].RunID, b.Decisions[0].Verdict, b.Decisions[0].InfoHash))
	}
	b.Summary = strings.Join(sentences, " ")
	return b, nil
}

// GetExplain is GET /api/explain?series=&episode=&infohash=&limit=&cursor=.
func (a *API) GetExplain(w http.ResponseWriter, r *http.Request) error {
	id, err := querySeriesID(r, "series")
	if err != nil {
		return err
	}
	if id == 0 {
		return badRequest("series: give a series id")
	}
	ep, err := QueryInt(r, "episode", 0)
	if err != nil {
		return err
	}
	limit, cursor, err := pageParams(r)
	if err != nil {
		return err
	}
	b, err := a.Explain(r.Context(), id, ep, r.URL.Query().Get("infohash"), limit, cursor)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// MediaTitle is the title of a catalog entry: its first, else its ID.
func MediaTitle(m metadata.Media) string {
	if len(m.Titles) > 0 {
		return m.Titles[0].Text
	}
	return m.ID.ID
}
