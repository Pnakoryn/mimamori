// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestRulesCRUD(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	in := Rule{
		Name: "prefer judas", Enabled: true, Priority: 5, Action: "prefer", Match: "any",
		Scope:      []int64{1, 2},
		Conditions: []RuleCondition{{Field: "episode.group", Op: "eq", Value: "Judas"}},
	}
	id, err := s.CreateRule(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	low, err := s.CreateRule(ctx, Rule{Name: "low", Action: "discard", Match: "all", Priority: -1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRule(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	in.ID = id
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("got %+v, want %+v", got, in)
	}
	empty, _ := s.GetRule(ctx, low)
	if empty.Scope == nil || len(empty.Scope) != 0 || empty.Conditions == nil || empty.Enabled {
		t.Fatalf("nil slices must round-trip as empty: %+v", empty)
	}

	in.Enabled, in.Scope = false, nil
	if err := s.UpdateRule(ctx, in); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListRules(ctx)
	if err != nil || len(list) != 2 || list[0].ID != id || list[0].Enabled || len(list[0].Scope) != 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := s.DeleteRule(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRule(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted = %v", err)
	}
	if err := s.UpdateRule(ctx, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update deleted = %v", err)
	}
	if err := s.DeleteRule(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete deleted = %v", err)
	}
}

func TestGroupPriority(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.ReplaceGroupPriority(ctx, 0, []string{"SubsPlease", "Erai-raws", "SubsPlease"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceGroupPriority(ctx, 42, []string{"Judas"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceGroupPriority(ctx, 0, []string{"ASW", "SubsPlease"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListGroupPriority(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []GroupPriority{{"ASW", 1, 0}, {"SubsPlease", 2, 0}, {"Judas", 1, 42}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestDecisions(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Unix(1_700_000_000, 0)
	if err := s.UpsertSeries(ctx, Series{ID: 7, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, "plan", true, now)
	if err != nil {
		t.Fatal(err)
	}
	ds := []Decision{
		{RunID: run, InfoHash: "bb", SeriesID: ptr(int64(7)), Verdict: VerdictSkipped, Reasons: []string{"ranked 2nd of 2"}},
		{RunID: run, InfoHash: "aa", Verdict: VerdictRejected},
	}
	if err := s.SaveDecisions(ctx, ds); err != nil {
		t.Fatal(err)
	}
	ds[0].Verdict = VerdictPicked
	if err := s.SaveDecisions(ctx, ds[:1]); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListDecisions(ctx, run)
	if err != nil || len(got) != 2 {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if got[0].InfoHash != "aa" || got[0].SeriesID != nil || got[0].Reasons == nil || len(got[0].Reasons) != 0 {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].Verdict != VerdictPicked || *got[1].SeriesID != 7 || got[1].Reasons[0] != "ranked 2nd of 2" {
		t.Fatalf("second = %+v", got[1])
	}
	if err := s.SaveDecisions(ctx, []Decision{{RunID: run, InfoHash: "cc", Verdict: "maybe"}}); err == nil {
		t.Fatal("bad verdict accepted")
	}

	run2, _ := s.StartRun(ctx, "plan", false, now.Add(time.Hour))
	if err := s.SaveDecisions(ctx, []Decision{{RunID: run2, InfoHash: "bb", Verdict: VerdictRejected}}); err != nil {
		t.Fatal(err)
	}
	hist, err := s.ListReleaseDecisions(ctx, "bb")
	if err != nil || len(hist) != 2 || hist[0].RunID != run2 {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	if err := s.FinishRun(ctx, run, now.Add(time.Minute), map[string]int{"picked": 1}, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(ctx, 999, now, nil, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finish missing = %v", err)
	}
}
