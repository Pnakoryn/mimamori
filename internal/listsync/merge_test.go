// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
)

func TestMergeStates(t *testing.T) {
	st := func(inst string, s animelist.Status, p int) State { return State{inst, s, p} }
	cur, plan, done, drop, pause, rep := animelist.StatusCurrent, animelist.StatusPlanning,
		animelist.StatusCompleted, animelist.StatusDropped, animelist.StatusPaused, animelist.StatusRepeating
	for _, tc := range []struct {
		name   string
		states []State
		rule   ProgressRule
		status animelist.Status
		prog   int
	}{
		{"none", nil, "", "", 0},
		{"one account is unchanged", []State{st("a", done, 12)}, "", done, 12},
		{"same status, least progress by default", []State{st("a", cur, 5), st("b", cur, 3)}, "", cur, 3},
		{"same status, explicit min", []State{st("a", cur, 5), st("b", cur, 3)}, ProgressMin, cur, 3},
		{"same status, max", []State{st("a", cur, 5), st("b", cur, 3)}, ProgressMax, cur, 5},
		{"watching beats completed and ignores its progress", []State{st("a", done, 12), st("b", cur, 4)}, "", cur, 4},
		{"planning beats completed: the planner gets every episode", []State{st("a", done, 12), st("b", plan, 0)}, "", plan, 0},
		{"watching beats planning", []State{st("a", plan, 0), st("b", cur, 2)}, "", cur, 2},
		{"repeating beats planning", []State{st("a", plan, 0), st("b", rep, 6)}, ProgressMax, rep, 6},
		{"paused beats dropped", []State{st("a", drop, 3), st("b", pause, 1)}, "", pause, 1},
		{"dropped by all stays dropped", []State{st("a", drop, 3), st("b", drop, 1)}, "", drop, 1},
		{"order does not matter", []State{st("b", cur, 3), st("a", cur, 5)}, "", cur, 3},
		{"unknown status wants least", []State{st("a", "WEIRD", 9), st("b", drop, 1)}, "", drop, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, prog := MergeStates(tc.states, tc.rule)
			if status != tc.status || prog != tc.prog {
				t.Fatalf("MergeStates = %s, %d; want %s, %d", status, prog, tc.status, tc.prog)
			}
		})
	}
}

// accountList gives a fake list another instance name.
type accountList struct {
	animelist.Provider
	name string
}

func (n accountList) Name() string { return n.name }

func TestAccountsDisagree(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	frieren := sample[0]
	mk := func(name string, status animelist.Status, progress int) animelist.Provider {
		e := anilistEntry(frieren, progress)
		e.Status = status
		return accountList{animelisttest.NewFake(animelist.Account{}, e), name}
	}
	s := New(mk("me", animelist.StatusCurrent, 5), []string{"CURRENT", "COMPLETED"})
	s.Add(mk("partner", animelist.StatusCurrent, 2), []string{"CURRENT", "COMPLETED"})
	res, err := s.Sync(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 1 || res.Merged != 1 {
		t.Fatalf("result = %+v", res)
	}
	got, _ := st.GetSeries(ctx, 154587)
	if got.ListStatus != "CURRENT" || got.Progress != 2 {
		t.Fatalf("merged state = %s %d, want CURRENT 2", got.ListStatus, got.Progress)
	}
	entries, _ := st.ListEntriesOf(ctx, 154587)
	if len(entries) != 2 || entries[0].Instance != "me" || entries[0].Progress != 5 ||
		entries[1].Instance != "partner" || entries[1].Progress != 2 {
		t.Fatalf("entries = %+v", entries)
	}

	// max: skipped once any account has watched it.
	s.Progress = ProgressMax
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.GetSeries(ctx, 154587); got.Progress != 5 {
		t.Fatalf("progress with max = %d", got.Progress)
	}

	// The partner finishes the show: only the account that still watches decides.
	s.Progress = ""
	s.Lists[1].Provider = mk("partner", animelist.StatusCompleted, 28)
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.GetSeries(ctx, 154587); got.ListStatus != "CURRENT" || got.Progress != 5 {
		t.Fatalf("after the partner completed = %s %d", got.ListStatus, got.Progress)
	}

	// Both gone from the lists: unmonitored, and no stale per-account rows remain.
	// "me" keeps another series: an empty answer is refused.
	s.Lists[0].Provider = accountList{animelisttest.NewFake(animelist.Account{}, anilistEntry(sample[1], 1)), "me"}
	s.Lists[1].Provider = accountList{animelisttest.NewFake(animelist.Account{}), "partner"}
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	if entries, _ = st.ListEntriesOf(ctx, 154587); len(entries) != 0 {
		t.Fatalf("stale entries: %+v", entries)
	}
	if got, _ = st.GetSeries(ctx, 154587); got.Monitored {
		t.Error("a series on no list is still monitored")
	}
}

// A series only one account has keeps that account's state, and a partner's list that
// fails fails the sync before anything is written.
func TestSeriesOfOneAccount(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sample := metadatatest.Sample()
	s := New(accountList{animelisttest.NewFake(animelist.Account{}, anilistEntry(sample[0], 4)), "me"}, []string{"CURRENT"})
	s.Add(accountList{animelisttest.NewFake(animelist.Account{}, anilistEntry(sample[1], 1)), "partner"}, []string{"CURRENT"})
	if _, err := s.Sync(ctx, st); err != nil {
		t.Fatal(err)
	}
	a, _ := st.GetSeries(ctx, 154587)
	b, _ := st.GetSeries(ctx, 182255)
	if a.Progress != 4 || b.Progress != 1 {
		t.Fatalf("progress = %d, %d", a.Progress, b.Progress)
	}
	if es, _ := st.ListEntriesOf(ctx, 182255); len(es) != 1 || es[0].Instance != "partner" {
		t.Fatalf("entries = %+v", es)
	}
}
