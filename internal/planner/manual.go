// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Manual search (docs/DESIGN.md §4.2.11): the user searches the sources for one series from
// its page, sees every result with the rules' verdict, and may grab one by hand. The search
// is not part of a run: it has its own limit on queries (Options.ManualQueries) and never
// touches the QueryBudget or the backoff state of the planner. It goes through the same
// source objects as the planner, so the sources' rate limiters hold for both.

// Relation says how a search result relates to the series searched for.
type Relation string

// Relations.
const (
	// RelSeries: the release was identified as the series.
	RelSeries Relation = "series"
	// RelOther: it was identified as another series.
	RelOther Relation = "other"
	// RelNone: it was not identified (or an ignore pattern matched).
	RelNone Relation = "none"
)

// Hit is one release a manual search found, judged as the planner would judge it.
type Hit struct {
	Release source.Release
	Info    release.Info
	Match   recognition.Match
	// Sources are the names of the sources that returned it.
	Sources  []string
	Relation Relation
	// OtherID and OtherTitle name the series of a RelOther hit.
	OtherID    int64
	OtherTitle string
	// Accepted, Rank (1-based among the accepted releases of its bucket) and Of are the rules
	// engine's verdict; Reasons say why.
	Accepted bool
	Rank, Of int
	Verdict  string
	Reasons  []string
	// Episodes are the whole episodes the release holds in the series' numbering; only set
	// for a RelSeries hit. NameEpisodes are the numbers its name states, for any hit.
	Episodes     []int
	NameEpisodes []int
	// Batch is true for a release holding several episodes.
	Batch bool
	// Have are the covered episodes the library has or is downloading already.
	Have []int
	// Held are the covered episodes the user skipped or blocked; grabbing the release needs
	// an explicit confirmation.
	Held []HeldEpisode
	// Tracked is the state of the download row of the same release ("" when there is none).
	Tracked store.DownloadState
	// NotLockedGroup is true when the series is locked to another group than the release's.
	// Grabbing it is allowed and leaves the lock alone.
	NotLockedGroup bool
}

// HeldEpisode is an episode the user keeps out of the downloads.
type HeldEpisode struct {
	Episode int
	State   store.EpisodeState
	Reason  string
}

// Grabbable reports whether the release can be grabbed for the series: it is identified as
// the series and the episodes it holds are known. Anything else needs a pin first.
func (h *Hit) Grabbable() bool { return h.Relation == RelSeries && len(h.Episodes) > 0 }

// ManualResult is the outcome of a manual search.
type ManualResult struct {
	SeriesID    int64
	SeriesTitle string
	At          time.Time
	// Text is the extra query the user typed, if any.
	Text string
	// Queries are the requests sent, one per source and text; Errors are source failures.
	Queries []QueryLog
	Errors  []string
	// Hits are ordered: identified as the series first (accepted, then rejected), then
	// unidentified, then identified as another series.
	Hits []Hit
}

// StoredSearch is what a manual search keeps for the page and for grabbing: the releases
// as the sources returned them. Verdicts are recomputed from the current rules and pins.
type StoredSearch struct {
	SeriesID int64
	At       time.Time
	Text     string
	Queries  []QueryLog
	Errors   []string
	Releases []source.Release
	// Sources maps an info hash to the sources that returned it.
	Sources map[string][]string
}

// ErrSeriesNotFound is returned for a series that is not in the catalog.
var ErrSeriesNotFound = errors.New("planner: no such series")

// Search asks every enabled source (the primary, then the fallback) for the series' titles
// and extra queries, plus text when given. A source that fails is not asked again, the
// others carry on. Store failures and cancellation are errors.
func (pl *Planner) Search(ctx context.Context, seriesID int64, text string) (*StoredSearch, error) {
	s, err := pl.series(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	r := &run{pl: pl}
	texts, err := r.searchTitles(ctx, s)
	if err != nil {
		return nil, err
	}
	if text = strings.TrimSpace(text); text != "" {
		texts = slices.DeleteFunc(texts, func(t string) bool { return strings.EqualFold(t, text) })
		texts = append([]string{text}, texts...)
	}
	texts = texts[:min(len(texts), pl.opts.ManualQueries)]

	out := &StoredSearch{SeriesID: seriesID, At: pl.opts.Now(), Text: text, Sources: map[string][]string{}}
	srcs := []source.Source{pl.src}
	if fb := pl.opts.Fallback; fb != nil && fb.Name() != pl.src.Name() {
		srcs = append(srcs, fb)
	}
	srcs = append(srcs, pl.indexers...)
	down := map[string]bool{}
	seen := map[string]bool{}
	for _, q := range texts {
		for i, src := range srcs {
			if down[src.Name()] {
				continue
			}
			if c, ok := source.CapabilitiesOf(src); ok && !c.TextSearch && slices.Contains(pl.indexers, src) {
				continue // a feed-only indexer cannot search
			}
			query := source.Query{Text: q, Category: pl.opts.Category, Filter: pl.opts.Filter}
			if i > 0 && slices.Contains(pl.indexers, src) { // indexers have their own categories
				query = source.Query{Text: q}
			}
			log := QueryLog{Purpose: PurposeManual, SeriesID: seriesID, Query: query, Source: src.Name(), Fallback: i > 0}
			rels, err := src.Search(ctx, query)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				down[src.Name()] = true
				log.Err = err.Error()
				out.Queries = append(out.Queries, log)
				out.Errors = append(out.Errors, fmt.Sprintf("%s query %q: %v", src.Name(), q, err))
				continue
			}
			log.Results = len(rels)
			log.Truncated = len(rels) >= pl.opts.ResultCap
			out.Queries = append(out.Queries, log)
			for _, rel := range rels {
				h := strings.ToLower(rel.InfoHash)
				if h == "" {
					continue
				}
				rel.InfoHash = h
				if !slices.Contains(out.Sources[h], rel.Source) {
					out.Sources[h] = append(out.Sources[h], rel.Source)
				}
				if !seen[h] {
					seen[h] = true
					out.Releases = append(out.Releases, rel)
				}
			}
		}
	}
	return out, nil
}

func (pl *Planner) series(ctx context.Context, id int64) (*store.Series, error) {
	s, err := pl.st.GetSeries(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrSeriesNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// Judge identifies and evaluates the releases of a stored search for its series with the
// current recognition and rules, and records each release's match like a run does.
func (pl *Planner) Judge(ctx context.Context, ss *StoredSearch) (*ManualResult, error) {
	s, err := pl.series(ctx, ss.SeriesID)
	if err != nil {
		return nil, err
	}
	all, err := pl.st.ListSeries(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*store.Series, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	dls, err := pl.st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	tracked := map[string]store.DownloadState{}
	for _, d := range dls {
		tracked[strings.ToLower(d.InfoHash)] = d.State
	}
	recs, err := pl.st.ListEpisodeStates(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	have := map[int]bool{}
	held := map[int]HeldEpisode{}
	for _, rec := range recs {
		if rec.State == ledger.Skipped || rec.State == ledger.Blocked {
			held[rec.Episode] = HeldEpisode{Episode: rec.Episode, State: rec.State, Reason: rec.Reason}
		}
		if rec.State == ledger.OnDisk || rec.State == ledger.Upgrading || rec.State == ledger.Downloading {
			have[rec.Episode] = true
		}
	}

	cands := make([]rules.Candidate, len(ss.Releases))
	hits := make([]Hit, len(ss.Releases))
	for i, rel := range ss.Releases {
		info := release.Parse(rel.Title)
		m := pl.ident.IdentifyRelease(rel.Title, rel.InfoHash)
		if err := pl.st.SetReleaseMatch(ctx, rel.InfoHash, releaseMatch(info, m)); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		c := rules.Candidate{Release: rel, Info: info, Match: m, Series: byID[m.SeriesID]}
		cands[i] = c
		h := Hit{Release: rel, Info: info, Match: m, Sources: slices.Clone(ss.Sources[rel.InfoHash]),
			Batch: info.IsBatch, NameEpisodes: nameEpisodes(&c), Tracked: tracked[rel.InfoHash]}
		switch {
		case m.Identified && m.SeriesID == s.ID:
			h.Relation = RelSeries
			h.Episodes, _ = episodesOf(&c, s)
			h.Batch = h.Batch || len(h.Episodes) > 1
			for _, e := range h.Episodes {
				if have[e] {
					h.Have = append(h.Have, e)
				}
				if he, ok := held[e]; ok {
					h.Held = append(h.Held, he)
				}
			}
		case m.Identified:
			h.Relation, h.OtherID = RelOther, m.SeriesID
			if o := byID[m.SeriesID]; o != nil {
				h.OtherTitle = seriesTitle(o)
			}
		default:
			h.Relation = RelNone
		}
		hits[i] = h
	}
	res := pl.rules.Evaluate(cands)
	for i := range hits {
		hits[i].Accepted, hits[i].Rank, hits[i].Of = res[i].Accepted, res[i].Rank, res[i].Of
		hits[i].Verdict, hits[i].Reasons = res[i].Verdict(), slices.Clone(res[i].Reasons)
		if hits[i].Relation == RelSeries {
			_, hits[i].NotLockedGroup = pl.rules.OffLock(s.ID, hits[i].Info.Group)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hitLess(&hits[i], &hits[j]) })
	return &ManualResult{SeriesID: s.ID, SeriesTitle: seriesTitle(s), At: ss.At, Text: ss.Text,
		Queries: ss.Queries, Errors: ss.Errors, Hits: hits}, nil
}

// SelectHits runs the series' hits through the selection a run makes for the wanted
// episodes (batches, singles, no two picks covering one episode) and returns the info
// hashes it picks. Only hits identified as the series take part.
func (pl *Planner) SelectHits(ctx context.Context, seriesID int64, hits []*Hit, wantedEps []int) (map[string]bool, error) {
	s, err := pl.series(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	t := &target{series: s, title: seriesTitle(s), wanted: slices.Clone(wantedEps), want: map[int]bool{},
		requested: map[int]bool{}}
	slices.Sort(t.wanted)
	for _, e := range t.wanted {
		t.want[e] = true
	}
	var cands []rules.Candidate
	for _, h := range hits {
		if h.Relation == RelSeries {
			cands = append(cands, rules.Candidate{Release: h.Release, Info: h.Info, Match: h.Match, Series: s})
		}
	}
	sel := pl.choose(t, cands, pl.rules.Evaluate(cands), map[string]store.DownloadState{})
	out := map[string]bool{}
	for i := range cands {
		if sel.picked[i] {
			out[cands[i].Release.InfoHash] = true
		}
	}
	return out, nil
}

// hitLess orders the hits: this series' accepted releases first, then its rejected ones,
// then the unidentified, then those of other series. Inside a group the newest episode
// comes first and the rules' rank decides between releases of the same episodes.
func hitLess(a, b *Hit) bool {
	if ga, gb := hitGroup(a), hitGroup(b); ga != gb {
		return ga < gb
	}
	if ea, eb := lastEpisode(a), lastEpisode(b); ea != eb {
		return ea > eb
	}
	if a.Accepted && b.Accepted && a.Rank != b.Rank {
		return a.Rank < b.Rank
	}
	return a.Release.Seeders > b.Release.Seeders
}

func hitGroup(h *Hit) int {
	switch {
	case h.Relation == RelSeries && h.Accepted:
		return 0
	case h.Relation == RelSeries:
		return 1
	case h.Relation == RelNone:
		return 2
	}
	return 3
}

func lastEpisode(h *Hit) int {
	if len(h.Episodes) > 0 {
		return slices.Max(h.Episodes)
	}
	if len(h.NameEpisodes) > 0 {
		return slices.Max(h.NameEpisodes)
	}
	return -1
}

// ManualPick builds the pick of a grabbed hit: every episode the release holds, with the
// rules' reasons and the note that the user chose it.
func ManualPick(seriesTitle string, seriesID int64, h *Hit) Pick {
	reasons := []string{"picked manually"}
	if !h.Accepted {
		reasons = append(reasons, "the rules would have rejected it, grabbed anyway")
	}
	reasons = append(reasons, h.Reasons...)
	reasons = append(reasons, "source: "+h.Release.Source)
	return Pick{SeriesID: seriesID, SeriesTitle: seriesTitle, Episodes: slices.Clone(h.Episodes), Batch: h.Batch,
		Release: h.Release, Info: h.Info, Match: h.Match, Reasons: reasons}
}
