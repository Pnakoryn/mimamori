// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// feedOnly is a source like SubsPlease: the latest feed with info hashes, nothing else.
type feedOnly struct{ *fakeSource }

func (feedOnly) Capabilities() source.Capabilities {
	return source.Capabilities{LatestFeed: true, InfoHash: true}
}

// withAiring adds an airing source named "rss" to the environment.
func (e *env) withAiring() *fakeSource {
	fs := &fakeSource{name: "rss", st: e.st, answers: map[string][]source.Release{}, errs: map[string]error{}}
	e.o.Airing = []source.Source{feedOnly{fs}}
	return fs
}

// rssRel is a release as the feed reports it: no seeders.
func rssRel(r source.Release) source.Release {
	r.Source, r.Seeders = "rss", 0
	return r
}

const latest = "latest feed"

func TestAiringSourceIsPreferredAndDeduplicated(t *testing.T) {
	e := newEnv(t, frieren)
	rss := e.withAiring()
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	rss.answers[latest] = []source.Release{rssRel(ep)}
	e.answer("c=1_2", ep) // nyaa's category feed has the same torrent, with seeders

	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v, errors %v", got, p.Errors)
	}
	if p.Picks[0].Release.Source != "rss" {
		t.Errorf("picked the %q copy, want the airing source's", p.Picks[0].Release.Source)
	}
	if p.Picks[0].Release.Seeders != 50 {
		t.Errorf("seeders = %d, want nyaa's 50 merged in", p.Picks[0].Release.Seeders)
	}
	if r := reasons(t, p, ep.Title); !strings.Contains(r, "source: rss (airing feed, preferred over fake)") {
		t.Errorf("reasons = %s", r)
	}
	n := 0
	for _, d := range p.Decisions(1) {
		if d.InfoHash == ep.InfoHash {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d decisions for one torrent, want 1", n)
	}
	// The airing feed is polled first; nyaa's SubsPlease feed is skipped because the airing
	// source delivered that group's releases, the other groups' feeds and the category are not.
	if !slices.Equal(rss.calls, []string{latest}) {
		t.Errorf("airing calls = %v", rss.calls)
	}
	if slices.Contains(e.src.calls, "u=SubsPlease") || !slices.Contains(e.src.calls, "u=Erai-raws") {
		t.Errorf("nyaa calls = %v", e.src.calls)
	}
	if q := p.Queries[0]; q.Purpose != PurposeAiring || q.Source != "rss" || q.Results != 1 {
		t.Errorf("first query = %+v", q)
	}
}

// A feed without seeder counts must not trip the "below min seeders" rule.
func TestAiringReleaseWithoutSeedersIsNotDiscarded(t *testing.T) {
	e := newEnv(t, frieren) // MinSeeders is 1
	rss := e.withAiring()
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	rss.answers[latest] = []source.Release{rssRel(ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v, errors %v", got, p.Errors)
	}
	if r := reasons(t, p, ep.Title); !strings.Contains(r, "source: rss (airing feed)") || strings.Contains(r, "preferred over") {
		t.Errorf("reasons = %s", r)
	}
}

// The same release from nyaa alone, without seeders, is still discarded.
func TestMinSeedersStillAppliesToSourcesWithSeeders(t *testing.T) {
	e := newEnv(t, frieren)
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	ep.Seeders = 0
	e.answer("u=SubsPlease", ep)
	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if len(p.Picks) != 0 {
		t.Fatalf("picks = %v", pickTitles(p))
	}
}

func TestAiringSourceFailureFallsBackToNyaaFeeds(t *testing.T) {
	e := newEnv(t, frieren)
	rss := e.withAiring()
	rss.errs[latest] = source.ErrBlocked
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	e.answer("u=SubsPlease", ep)

	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v", got)
	}
	if len(p.Errors) != 1 || !strings.Contains(p.Errors[0], "rss") {
		t.Errorf("errors = %v", p.Errors)
	}
	if !slices.Contains(e.src.calls, "u=SubsPlease") {
		t.Errorf("nyaa calls = %v", e.src.calls)
	}
}

// A source that can search is not an airing source, whatever it is configured as.
func TestAiringIgnoresSourcesThatSearch(t *testing.T) {
	e := newEnv(t, frieren)
	fs := &fakeSource{name: "rss", st: e.st, answers: map[string][]source.Release{}, errs: map[string]error{}}
	e.o.Airing = []source.Source{fs} // no capabilities declared
	e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}, Mode: ModeFeeds})
	if len(fs.calls) != 0 {
		t.Errorf("polled %v", fs.calls)
	}
}
