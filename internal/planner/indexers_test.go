// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// indexer is a fake Torznab instance: a fakeSource with capabilities and a query share.
type indexer struct {
	*fakeSource
	share int
	feed  bool // LatestFeed
	text  bool // TextSearch
}

func (i *indexer) Capabilities() source.Capabilities {
	return source.Capabilities{TextSearch: i.text, LatestFeed: i.feed, InfoHash: true, Seeders: true}
}
func (i *indexer) QueryShare() int { return i.share }

// withIndexer adds an indexer named name to the environment.
func (e *env) withIndexer(name string, share int) *indexer {
	ix := &indexer{fakeSource: &fakeSource{name: name, st: e.st, answers: map[string][]source.Release{}, errs: map[string]error{}},
		share: share, feed: true, text: true}
	e.o.Indexers = append(e.o.Indexers, ix)
	return ix
}

func fromIndexer(name string, r source.Release) source.Release {
	r.Source = name
	return r
}

// An indexer is asked for what the primary source leaves uncovered, with its own query
// (no nyaa category or filter), and the release says where it came from.
func TestIndexerFillsGaps(t *testing.T) {
	e := newEnv(t, bocchi)
	ix := e.withIndexer("tracker", 5)
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	ix.answers["Bocchi the Rock!"] = []source.Release{fromIndexer("tracker", ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v, errors %v", got, p.Errors)
	}
	if len(e.src.calls) != 1 || len(ix.calls) != 1 || len(p.Queries) != 2 {
		t.Errorf("calls: primary %v, indexer %v, log %d", e.src.calls, ix.calls, len(p.Queries))
	}
	if q := p.Queries[1]; !q.Fallback || q.Source != "tracker" || q.Query.Category != "" || q.Query.Filter != 0 {
		t.Errorf("indexer query log = %+v", q)
	}
	if r := strings.Join(p.Picks[0].Reasons, " | "); !strings.Contains(r, "source: tracker (indexer: the other sources left episodes uncovered)") {
		t.Errorf("reasons = %s", r)
	}
}

// Nothing is asked of an indexer when the primary source covers the wanted episodes.
func TestIndexerNotAskedWhenCovered(t *testing.T) {
	e := newEnv(t, bocchi)
	ix := e.withIndexer("tracker", 5)
	e.answer("Bocchi the Rock!", single("SubsPlease", bocchi.romaji, 3, 1080))
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if len(ix.calls) != 0 || len(p.Queries) != 1 {
		t.Errorf("indexer calls = %v, log %d", ix.calls, len(p.Queries))
	}
}

// The share caps the requests per run and does not use the query budget.
func TestIndexerShare(t *testing.T) {
	e := newEnv(t, bocchi, spy, frieren)
	ix := e.withIndexer("tracker", 2)
	e.o.QueryBudget = 3
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3), want(spy.id, 3), want(frieren.id, 3)}, Mode: ModeBackfill})
	if len(ix.calls) != 2 {
		t.Errorf("indexer calls = %v, want 2 (its share)", ix.calls)
	}
	if len(e.src.calls) != 3 {
		t.Errorf("primary calls = %v, want 3 (the budget)", e.src.calls)
	}
	n := 0
	for _, q := range p.Queries {
		if q.Source == "tracker" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d indexer queries logged", n)
	}
}

// When the primary source is down the indexers still serve the backfill.
func TestIndexerWhenPrimaryIsDown(t *testing.T) {
	e := newEnv(t, bocchi, spy)
	ix := e.withIndexer("tracker", 5)
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	ep := single("SubsPlease", spy.romaji, 3, 1080)
	ix.answers["Bocchi the Rock!"] = []source.Release{fromIndexer("tracker", single("SubsPlease", bocchi.romaji, 3, 1080))}
	ix.answers[spy.romaji] = []source.Release{fromIndexer("tracker", ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3), want(spy.id, 3)}, Mode: ModeBackfill})
	if len(e.src.calls) != 1 { // nyaa is not asked again once it failed
		t.Errorf("primary calls = %v", e.src.calls)
	}
	if len(p.Picks) != 2 {
		t.Fatalf("picks = %v, errors %v", pickTitles(p), p.Errors)
	}
}

// A failing indexer is left alone for the rest of the run, and does not stop the others.
func TestIndexerFailure(t *testing.T) {
	e := newEnv(t, bocchi, spy)
	bad := e.withIndexer("bad", 5)
	good := e.withIndexer("good", 5)
	bad.errs["Bocchi the Rock!"] = source.ErrBlocked
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	good.answers["Bocchi the Rock!"] = []source.Release{fromIndexer("good", ep)}
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3), want(spy.id, 3)}, Mode: ModeBackfill})
	if len(bad.calls) != 1 {
		t.Errorf("failed indexer was asked %v", bad.calls)
	}
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Errorf("picks = %v", got)
	}
	if len(p.Errors) != 1 {
		t.Errorf("errors = %v", p.Errors)
	}
}

// The same torrent from the primary source and an indexer is one candidate, the primary's.
func TestIndexerDuplicateKeepsPrimaryCopy(t *testing.T) {
	e := newEnv(t, bocchi)
	ix := e.withIndexer("tracker", 5)
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	other := single("Erai-raws", bocchi.romaji, 4, 1080)
	e.answer("Bocchi the Rock!", ep)
	ix.answers["Bocchi the Rock!"] = []source.Release{fromIndexer("tracker", ep), fromIndexer("tracker", other)}
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3, 4)}, Mode: ModeBackfill})
	for _, pk := range p.Picks {
		if pk.Release.InfoHash == ep.InfoHash && pk.Release.Source != "fake" {
			t.Errorf("duplicate came from %q, want the primary copy", pk.Release.Source)
		}
	}
	if len(p.Picks) != 2 {
		t.Errorf("picks = %v", pickTitles(p))
	}
}

// The feeds include each indexer's latest feed, once.
func TestIndexerLatestFeed(t *testing.T) {
	e := newEnv(t, frieren)
	ix := e.withIndexer("tracker", 5)
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	ix.answers["latest feed"] = []source.Release{fromIndexer("tracker", ep)}
	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v, errors %v", got, p.Errors)
	}
	if len(ix.calls) != 1 || !p.FeedsPolled {
		t.Errorf("indexer calls %v, polled %v", ix.calls, p.FeedsPolled)
	}

	// A feed-only indexer is not asked for text searches; a search-only one has no feed.
	e2 := newEnv(t, bocchi)
	feedOnly := e2.withIndexer("feedonly", 5)
	feedOnly.text = false
	searchOnly := e2.withIndexer("searchonly", 5)
	searchOnly.feed = false
	e2.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}})
	if slices.Contains(feedOnly.calls, "Bocchi the Rock!") {
		t.Errorf("feed-only indexer searched: %v", feedOnly.calls)
	}
	if slices.Contains(searchOnly.calls, "latest feed") {
		t.Errorf("search-only indexer polled for its feed: %v", searchOnly.calls)
	}
	if len(feedOnly.calls) != 1 || len(searchOnly.calls) == 0 {
		t.Errorf("calls: %v, %v", feedOnly.calls, searchOnly.calls)
	}
}
