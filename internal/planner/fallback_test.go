// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// withFallback adds a fallback source named "tosho" to the environment.
func (e *env) withFallback() *fakeSource {
	fb := &fakeSource{name: "tosho", st: e.st, answers: map[string][]source.Release{}, errs: map[string]error{}}
	e.o.Fallback = fb
	return fb
}

// toshoRel is a release as the fallback source reports it.
func toshoRel(r source.Release) source.Release {
	r.Source = "tosho"
	return r
}

func reasons(t *testing.T, p *Plan, title string) string {
	t.Helper()
	return strings.Join(decision(t, p, title).Reasons, " | ")
}

func TestFallbackWhenPrimaryIsBlocked(t *testing.T) {
	e := newEnv(t, bocchi)
	fb := e.withFallback()
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	fb.answers["Bocchi the Rock!"] = []source.Release{toshoRel(ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v, errors %v", got, p.Errors)
	}
	if len(e.src.calls) != 1 || len(fb.calls) != 1 || len(p.Queries) != 2 {
		t.Errorf("calls: primary %v, fallback %v, log %d", e.src.calls, fb.calls, len(p.Queries))
	}
	if q := p.Queries[1]; !q.Fallback || q.Source != "tosho" || q.Results != 1 {
		t.Errorf("fallback query log = %+v", q)
	}
	r := strings.Join(p.Picks[0].Reasons, " | ")
	if !strings.Contains(r, "source: tosho (fallback: fake failed: source: blocked") {
		t.Errorf("pick reasons = %s", r)
	}
	if got := reasons(t, p, ep.Title); !strings.Contains(got, "source: tosho (fallback") {
		t.Errorf("decision reasons = %s", got)
	}
	if len(p.Errors) != 1 { // the primary's failure is still reported
		t.Errorf("errors = %v", p.Errors)
	}
}

func TestFallbackWhenPrimaryFindsNothing(t *testing.T) {
	e := newEnv(t, bocchi)
	fb := e.withFallback()
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	fb.answers["Bocchi the Rock!"] = []source.Release{toshoRel(ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v", got)
	}
	if r := strings.Join(p.Picks[0].Reasons, " | "); !strings.Contains(r, "fallback: fake found nothing") {
		t.Errorf("reasons = %s", r)
	}
	if len(p.Errors) != 0 {
		t.Errorf("errors = %v", p.Errors)
	}
}

func TestFallbackNotAskedWhenPrimaryAnswers(t *testing.T) {
	e := newEnv(t, bocchi)
	fb := e.withFallback()
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	e.answer("Bocchi the Rock!", ep)
	fb.answers["Bocchi the Rock!"] = []source.Release{toshoRel(single("Erai-raws", bocchi.romaji, 3, 1080))}

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	if len(fb.calls) != 0 || len(p.Queries) != 1 {
		t.Errorf("fallback calls = %v, log %d", fb.calls, len(p.Queries))
	}
	if r := strings.Join(p.Picks[0].Reasons, " | "); !strings.Contains(r, "source: fake") || strings.Contains(r, "fallback") {
		t.Errorf("reasons = %s", r)
	}
}

func TestFallbackNotUsedForFeeds(t *testing.T) {
	e := newEnv(t, frieren)
	fb := e.withFallback()
	e.src.errs["u=SubsPlease"] = source.ErrBlocked
	ep := single("SubsPlease", frieren.romaji, 7, 1080)
	fb.answers[frieren.romaji] = []source.Release{toshoRel(ep)}

	p := e.plan(Request{Wanted: []wanted.Result{want(frieren.id, 7)}})
	// The feed failed, the other feeds are skipped; the backfill goes to the fallback alone.
	if len(e.src.calls) != 1 || len(fb.calls) == 0 {
		t.Fatalf("primary calls %v, fallback calls %v", e.src.calls, fb.calls)
	}
	if got := pickTitles(p); !slices.Equal(got, []string{ep.Title}) {
		t.Fatalf("picks = %v", got)
	}
	if r := strings.Join(p.Picks[0].Reasons, " | "); !strings.Contains(r, "fallback: fake failed") {
		t.Errorf("reasons = %s", r)
	}
	if p.FeedsPolled {
		t.Error("a failed feed poll must not count as polled")
	}
}

func TestFallbackDuplicateKeepsPrimaryCopy(t *testing.T) {
	e := newEnv(t, bocchi)
	fb := e.withFallback()
	ep := single("SubsPlease", bocchi.romaji, 3, 1080)
	other := single("Erai-raws", bocchi.romaji, 4, 1080)
	e.answer("Bocchi the Rock!", ep)
	// nyaa also answers a refinement-free query with ep only; the fallback is asked for
	// episode 4 and repeats ep.
	fb.answers["Bocchi the Rock!"] = []source.Release{toshoRel(ep), toshoRel(other)}
	e.o.ResultCap = 1 // nyaa's answer looks cut off, so the title is refined ... but 3 is covered

	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3, 4)}, Mode: ModeBackfill})
	n := 0
	for _, d := range p.Decisions(1) {
		if d.InfoHash == ep.InfoHash {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d decisions for the duplicate, want 1", n)
	}
	for _, pk := range p.Picks {
		if pk.Release.InfoHash == ep.InfoHash && pk.Release.Source != "fake" {
			t.Errorf("duplicate came from %q, want the primary copy", pk.Release.Source)
		}
	}
}

func TestFallbackRequestsCountAgainstBudget(t *testing.T) {
	e := newEnv(t, bocchi, spy)
	fb := e.withFallback()
	e.o.QueryBudget = 3
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3), want(spy.id, 3)}, Mode: ModeBackfill})
	// Each series: primary (nothing) + fallback (nothing). Budget 3 allows 3 requests.
	if got := len(e.src.calls) + len(fb.calls); got != 3 || len(p.Queries) != 3 {
		t.Errorf("requests = %d (primary %v, fallback %v), log %d", got, e.src.calls, fb.calls, len(p.Queries))
	}
	if !strings.Contains(p.Unresolved[1].Reason, "budget") && !strings.Contains(p.Unresolved[0].Reason, "budget") {
		t.Errorf("unresolved = %+v", p.Unresolved)
	}
}

func TestBothSourcesDown(t *testing.T) {
	e := newEnv(t, bocchi, spy)
	fb := e.withFallback()
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	fb.errs["Bocchi the Rock!"] = source.ErrBlocked
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3), want(spy.id, 3)}, Mode: ModeBackfill})
	if len(e.src.calls) != 1 || len(fb.calls) != 1 {
		t.Errorf("calls: %v, %v; nothing more after both failed", e.src.calls, fb.calls)
	}
	if len(p.Errors) != 2 || len(p.States) != 0 {
		t.Errorf("errors %v, states %+v", p.Errors, p.States)
	}
}

func TestNoFallbackBehavesAsBefore(t *testing.T) {
	e := newEnv(t, bocchi)
	p := e.plan(Request{Wanted: []wanted.Result{want(bocchi.id, 3)}, Mode: ModeBackfill})
	for _, q := range p.Queries {
		if q.Fallback {
			t.Errorf("fallback query without a fallback source: %+v", q)
		}
	}
}
