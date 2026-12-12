// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"context"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

var timeZero = time.Unix(0, 0)

func TestDefaultRulesCompile(t *testing.T) {
	for _, r := range DefaultRules() {
		if err := Validate(r); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
	}
}

func TestSeedAndLoad(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	seeded, err := Seed(ctx, st, testPrefs)
	if err != nil || !seeded {
		t.Fatalf("first seed = %v, %v", seeded, err)
	}
	rs, _ := st.ListRules(ctx)
	if len(rs) != len(DefaultRules()) {
		t.Fatalf("rules = %d", len(rs))
	}
	gs, _ := st.ListGroupPriority(ctx)
	if len(gs) != 3 || gs[0].Group != "SubsPlease" || gs[0].Rank != 1 || gs[2].Group != "ASW" {
		t.Fatalf("groups = %+v", gs)
	}

	e, err := Load(ctx, st, testPrefs)
	if err != nil {
		t.Fatal(err)
	}
	cands := []Candidate{cand("erai", "Erai-raws", 1080), cand("sp", "SubsPlease", 1080), cand("sp720", "SubsPlease", 720)}
	cands[2].Release.Remake = true
	res := e.Evaluate(cands)
	if res[1].Rank != 1 || res[0].Rank != 2 || res[2].Accepted {
		t.Fatalf("results = %+v", res)
	}

	// Decisions persist with their reasons.
	run, err := st.StartRun(ctx, "plan", true, timeZero)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	dec := store.Decision{RunID: run, InfoHash: cands[0].Release.InfoHash, Verdict: res[0].Verdict(), Reasons: res[0].Reasons}
	if err := st.SaveDecisions(ctx, []store.Decision{dec}); err != nil {
		t.Fatal(err)
	}
	ds, _ := st.ListDecisions(ctx, run)
	if len(ds) != 1 || ds[0].InfoHash != "erai" || ds[0].Reasons[0] != res[0].Reasons[0] {
		t.Fatalf("decisions = %+v", ds)
	}

	// Seeding happens once: the user's edits, including deleting everything, are kept.
	for _, r := range rs {
		if err := st.DeleteRule(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if seeded, err := Seed(ctx, st, testPrefs); err != nil || seeded {
		t.Fatalf("second seed = %v, %v", seeded, err)
	}
	if rs, _ := st.ListRules(ctx); len(rs) != 0 {
		t.Fatalf("rules re-seeded: %d", len(rs))
	}

	// A broken stored rule stops Load rather than being skipped.
	if _, err := st.CreateRule(ctx, store.Rule{Name: "bad", Enabled: true, Action: "discard"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, st, testPrefs); err == nil {
		t.Fatal("Load accepted an invalid rule")
	}
}

func TestLoadWithoutRanking(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	e, err := Load(ctx, st, testPrefs)
	if err != nil {
		t.Fatal(err)
	}
	cands := []Candidate{cand("720", "X", 720), cand("1080", "X", 1080)}
	if w := winner(t, cands, e.Evaluate(cands)); w != "1080" {
		t.Fatalf("winner = %s", w)
	}
}

func TestFieldOpsCoverEveryField(t *testing.T) {
	ops := FieldOps()
	for _, f := range Fields() {
		if len(ops[f]) == 0 {
			t.Errorf("field %s has no operators", f)
		}
	}
	if len(ops) != len(Fields()) {
		t.Errorf("%d fields with operators, %d fields", len(ops), len(Fields()))
	}
}

// Load reads the blocked releases: a blocked release is rejected with the date, an unblocked
// one is eligible again; other series and other releases are not touched.
func TestLoadRejectsBlockedReleases(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.BlockRelease(ctx, store.BlockedRelease{SeriesID: 1, InfoHash: "ABC", Title: "x",
		BlockedAt: time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC), BlockedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	eval := func() []Result {
		e, err := Load(ctx, st, testPrefs)
		if err != nil {
			t.Fatal(err)
		}
		return e.Evaluate([]Candidate{cand("abc", "SubsPlease", 1080), cand("def", "SubsPlease", 1080)})
	}
	res := eval()
	if res[0].Accepted || len(res[0].Reasons) != 1 || res[0].Reasons[0] != "blocked by you on 2026-11-29" || !res[1].Accepted {
		t.Fatalf("results = %+v", res)
	}
	if err := st.UnblockRelease(ctx, 1, "abc"); err != nil {
		t.Fatal(err)
	}
	if res := eval(); !res[0].Accepted {
		t.Errorf("unblocked release still rejected: %+v", res[0])
	}
}
