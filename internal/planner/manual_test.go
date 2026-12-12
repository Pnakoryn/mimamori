// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/source"
)

func TestManualSearchQueriesBothSourcesWithinItsOwnCap(t *testing.T) {
	e := newEnv(t, bocchi)
	ctx := context.Background()
	if err := e.st.AddSeriesQuery(ctx, bocchi.id, "bocchi bd"); err != nil {
		t.Fatal(err)
	}
	e.answer("Bocchi the Rock!", single("SubsPlease", "Bocchi the Rock!", 3, 1080))
	fb := &fakeSource{name: "fallback", st: e.st, answers: map[string][]source.Release{
		"Bocchi the Rock!": {single("SubsPlease", "Bocchi the Rock!", 3, 1080), single("Erai-raws", "Bocchi the Rock!", 4, 1080)},
	}, errs: map[string]error{}}
	e.o.Fallback = fb
	e.o.QueryBudget = 1 // the planner's budget does not apply to a manual search
	pl := New(e.st, e.src, e.eng, e.rl, e.o)

	ss, err := pl.Search(ctx, bocchi.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"bocchi bd", "Bocchi the Rock!", "BTR"}; !slices.Equal(e.src.calls, want) {
		t.Errorf("primary asked %q, want %q", e.src.calls, want)
	}
	if len(fb.calls) != 3 || len(ss.Queries) != 6 {
		t.Errorf("fallback asked %q, %d queries logged", fb.calls, len(ss.Queries))
	}
	for _, q := range ss.Queries {
		if q.Purpose != PurposeManual || q.SeriesID != bocchi.id {
			t.Errorf("query %+v", q)
		}
	}
	if len(ss.Releases) != 2 {
		t.Errorf("%d releases, want the two distinct ones", len(ss.Releases))
	}

	// The cap on query texts is its own option.
	e.src.calls, fb.calls = nil, nil
	e.o.ManualQueries = 1
	if _, err := New(e.st, e.src, e.eng, e.rl, e.o).Search(ctx, bocchi.id, "my text"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.src.calls, []string{"my text"}) || len(fb.calls) != 1 {
		t.Errorf("capped search asked %q / %q", e.src.calls, fb.calls)
	}
}

func TestManualSearchSurvivesASourceFailure(t *testing.T) {
	e := newEnv(t, bocchi)
	ctx := context.Background()
	e.src.errs["Bocchi the Rock!"] = source.ErrBlocked
	fb := &fakeSource{name: "fallback", st: e.st, answers: map[string][]source.Release{
		"Bocchi the Rock!": {single("SubsPlease", "Bocchi the Rock!", 4, 1080)}, "BTR": nil,
	}, errs: map[string]error{}}
	e.o.Fallback = fb
	pl := New(e.st, e.src, e.eng, e.rl, e.o)
	ss, err := pl.Search(ctx, bocchi.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ss.Errors) != 1 || len(e.src.calls) != 1 || len(ss.Releases) != 1 {
		t.Errorf("errors %v, primary asked %q, %d releases", ss.Errors, e.src.calls, len(ss.Releases))
	}
	if q := ss.Queries[0]; q.Err == "" || q.Source != "fake" {
		t.Errorf("first query %+v", q)
	}
	if _, err := pl.Search(ctx, 999, ""); !errors.Is(err, ErrSeriesNotFound) {
		t.Errorf("unknown series: %v", err)
	}
}

func TestManualJudgeRanksAndExplains(t *testing.T) {
	e := newEnv(t, bocchi, frieren)
	ctx := context.Background()
	ss := &StoredSearch{SeriesID: bocchi.id, Sources: map[string][]string{}, Releases: []source.Release{
		single("Erai-raws", "Bocchi the Rock!", 4, 1080),
		single("SubsPlease", "Bocchi the Rock!", 4, 1080),
		single("SubsPlease", "Bocchi the Rock!", 5, 1080),
		single("SubsPlease", "Sousou no Frieren", 4, 1080),
		rel("[Foo] Something Entirely Else - 01 (1080p)", 1, 50),
		rel("[SubsPlease] Bocchi the Rock! - 06 (1080p) [CCCC0006].mkv", 1, 0), // no seeders
	}}
	pl := New(e.st, e.src, e.eng, e.rl, e.o)
	res, err := pl.Judge(ctx, ss)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range res.Hits {
		got = append(got, string(h.Relation)+"/"+h.Verdict)
	}
	want := []string{"series/picked", "series/picked", "series/skipped", "series/rejected", "none/rejected", "other/picked"}
	if !slices.Equal(got, want) {
		t.Errorf("hits %v, want %v", got, want)
	}
	// Episode 5 first (newest), then episode 4 with the preferred group ranked before the other.
	if h := res.Hits[0]; !slices.Equal(h.Episodes, []int{5}) || !h.Grabbable() {
		t.Errorf("first hit %+v", h)
	}
	if a, b := res.Hits[1], res.Hits[2]; a.Info.Group != "SubsPlease" || a.Rank != 1 || b.Info.Group != "Erai-raws" || b.Rank != 2 || b.Of != 2 {
		t.Errorf("episode 4 hits: %s %d/%d, %s %d/%d", a.Info.Group, a.Rank, a.Of, b.Info.Group, b.Rank, b.Of)
	}
	if h := res.Hits[3]; len(h.Reasons) == 0 || h.Grabbable() == false {
		t.Errorf("rejected hit %+v", h)
	}
	if h := res.Hits[5]; h.OtherID != frieren.id || h.OtherTitle != frieren.romaji || h.Grabbable() {
		t.Errorf("other series' hit %+v", h)
	}
	pick := ManualPick(res.SeriesTitle, bocchi.id, &res.Hits[3])
	if pick.Reasons[0] != "picked manually" || pick.Reasons[1] != "the rules would have rejected it, grabbed anyway" ||
		!slices.Equal(pick.Episodes, []int{6}) {
		t.Errorf("pick %+v", pick)
	}
}
