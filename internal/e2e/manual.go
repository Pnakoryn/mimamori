// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// ManualSearch is a manual search on the series page (a step action).
type ManualSearch struct {
	Series int    `yaml:"series"`
	Query  string `yaml:"query"` // extra text, optional
}

// ManualRelease addresses a release of the last manual search of a series by a title substring.
type ManualRelease struct {
	Series  int    `yaml:"series"`
	Release string `yaml:"release"`
	// Confirm is the confirmation a grab needs when the release covers skipped or blocked episodes.
	Confirm bool `yaml:"confirm"`
}

// SearchExpect are the expectations of a manual search.
type SearchExpect struct {
	// Queries is the number of requests the search sent (to every source together).
	Queries *int `yaml:"queries"`
	// Results is the complete list of results, in the order shown.
	Results *[]SearchResult `yaml:"results"`
	// Errors are substrings the reported source problems must contain.
	Errors []string `yaml:"errors"`
}

// SearchResult is an expected result of a manual search.
type SearchResult struct {
	Release  string `yaml:"release"`  // substring of the title
	Relation string `yaml:"relation"` // series, other, none
	Verdict  string `yaml:"verdict"`  // picked, skipped, rejected
	Episodes string `yaml:"episodes"` // as "3-4"; empty: none
	// Grabbable is the expected state of the grab button.
	Grabbable bool `yaml:"grabbable"`
	// Held are the skipped or blocked episodes the release covers, as "3,5"; empty: none.
	Held string `yaml:"held"`
	// Reason is a substring of the reasons; not checked when empty.
	Reason string `yaml:"reason"`
}

// QbitTags are the tags a torrent in qBittorrent must carry.
type QbitTags struct {
	Release string   `yaml:"release"`
	Tags    []string `yaml:"tags"`
}

// manualStep is what the manual actions of a step produced.
type manualStep struct {
	search *planner.ManualResult
	grabs  []string // the action of each grab, or "error"
	errs   []string
}

// runManual performs the manual actions of a step: pin, search, grab. Pin and grab address
// releases of the search before the step.
func runManual(ctx context.Context, t *testing.T, svc *manual.Service, st *store.Store, step *Step) *manualStep {
	t.Helper()
	out := &manualStep{}
	find := func(r ManualRelease) *planner.Hit {
		res, err := svc.Last(ctx, int64(r.Series))
		if err != nil {
			t.Fatalf("last search of %d: %v", r.Series, err)
		}
		for i := range res.Hits {
			if strings.Contains(res.Hits[i].Release.Title, r.Release) {
				return &res.Hits[i]
			}
		}
		t.Fatalf("the last search of %d has no release containing %q", r.Series, r.Release)
		return nil
	}
	for _, p := range step.Pin {
		h := find(p)
		ed := &recognition.Editor{Store: st}
		if err := ed.AddPin(ctx, store.PinInfoHash, h.Release.InfoHash, int64(p.Series)); err != nil {
			t.Fatalf("pin %q: %v", p.Release, err)
		}
	}
	if s := step.Search; s != nil {
		res, err := svc.Search(ctx, int64(s.Series), s.Query)
		if err != nil {
			t.Fatalf("manual search of %d: %v", s.Series, err)
		}
		out.search = res
	}
	for _, g := range step.Grab {
		h := find(g)
		o, err := svc.Grab(ctx, int64(g.Series), h.Release.InfoHash, g.Confirm)
		if err != nil {
			out.grabs = append(out.grabs, "error")
			out.errs = append(out.errs, err.Error())
			continue
		}
		out.grabs = append(out.grabs, string(o.Entry.Action))
	}
	return out
}

// checkManual compares the outcome of the manual actions with the expectations of the step.
func checkManual(t *testing.T, w *world, got *manualStep, step *Step, fail func(string, ...any)) {
	t.Helper()
	ex := step.Expect
	if ex.Search != nil {
		if got.search == nil {
			fail("the step expects a search but did not search")
		} else {
			checkSearch(got.search, ex.Search, fail)
		}
	}
	if ex.Grabs != nil {
		counts := map[string]int{}
		for _, a := range got.grabs {
			counts[a]++
		}
		compareCounts(counts, ex.Grabs, "grabs", fail)
	}
	for _, sub := range ex.GrabErrors {
		if !slices.ContainsFunc(got.errs, func(e string) bool { return strings.Contains(e, sub) }) {
			fail("no grab error contains %q: %q", sub, got.errs)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, want := range ex.QbitTags {
		it, ok := w.findFeedLocked(want.Release)
		if !ok {
			t.Fatalf("qbit_tags: %q matches no feed", want.Release)
		}
		i := slices.IndexFunc(w.torrents, func(tr Torrent) bool { return tr.Hash == it.hash })
		switch {
		case i < 0:
			fail("qbit_tags: qBittorrent holds no torrent %q", want.Release)
		case !slices.Equal(sortedCopy(w.torrents[i].Tags), sortedCopy(want.Tags)):
			fail("torrent %q has tags %q, want %q", want.Release, w.torrents[i].Tags, want.Tags)
		}
	}
}

func heldText(h []planner.HeldEpisode) string {
	var eps []int
	for _, e := range h {
		eps = append(eps, e.Episode)
	}
	return library.FormatRanges(eps)
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

func checkSearch(res *planner.ManualResult, want *SearchExpect, fail func(string, ...any)) {
	if want.Queries != nil && len(res.Queries) != *want.Queries {
		fail("the search sent %d requests, want %d: %+v", len(res.Queries), *want.Queries, res.Queries)
	}
	for _, sub := range want.Errors {
		if !slices.ContainsFunc(res.Errors, func(e string) bool { return strings.Contains(e, sub) }) {
			fail("no search error contains %q: %q", sub, res.Errors)
		}
	}
	if want.Results == nil {
		return
	}
	var got []string
	for _, h := range res.Hits {
		got = append(got, fmt.Sprintf("%s [%s/%s eps %s grab=%v]", h.Release.Title, h.Relation, h.Verdict,
			library.FormatRanges(h.Episodes), h.Grabbable()))
	}
	if len(res.Hits) != len(*want.Results) {
		fail("the search found %d results, want %d:\n  %s", len(res.Hits), len(*want.Results), strings.Join(got, "\n  "))
		return
	}
	for i, wr := range *want.Results {
		h := res.Hits[i]
		bad := !strings.Contains(h.Release.Title, wr.Release) || string(h.Relation) != wr.Relation ||
			h.Verdict != wr.Verdict || library.FormatRanges(h.Episodes) != wr.Episodes ||
			h.Grabbable() != wr.Grabbable || heldText(h.Held) != wr.Held ||
			(wr.Reason != "" && !strings.Contains(strings.Join(h.Reasons, "; "), wr.Reason))
		if bad {
			fail("result %d is %s\n  reasons %q\nwant release %q relation %s verdict %s episodes %q grabbable %v reason %q\nall results:\n  %s",
				i+1, got[i], h.Reasons, wr.Release, wr.Relation, wr.Verdict, wr.Episodes, wr.Grabbable, wr.Reason,
				strings.Join(got, "\n  "))
		}
	}
}
