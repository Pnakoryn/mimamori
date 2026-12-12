// SPDX-License-Identifier: GPL-3.0-or-later

package wanted

import (
	"reflect"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func ip(n int) *int { return &n }

// preset is a fresh install's gate chain with a former policy applied.
func preset(p Policy) gates.Config { return p.Preset(gates.Default()) }

var now = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

func mon(status string, eps, next *int, progress int) Series {
	return Series{AiringStatus: status, Episodes: eps, NextAiringEp: next, Progress: progress, Monitored: true}
}

func TestCompute(t *testing.T) {
	tests := []struct {
		name          string
		in            Input
		wantExpected  []int
		wantWanted    []int
		wantUncertain bool
		wantExcluded  map[Reason][]int
	}{
		{
			name:         "finished, nothing local",
			in:           Input{Series: mon("FINISHED", ip(4), nil, 0)},
			wantExpected: []int{1, 2, 3, 4}, wantWanted: []int{1, 2, 3, 4},
		},
		{
			name:         "finished, partly local",
			in:           Input{Series: mon("FINISHED", ip(4), nil, 0), Local: []int{1, 2, 4}},
			wantExpected: []int{1, 2, 3, 4}, wantWanted: []int{3},
			wantExcluded: map[Reason][]int{ReasonLocal: {1, 2, 4}},
		},
		{
			name:         "releasing uses next airing minus one",
			in:           Input{Series: mon("RELEASING", ip(12), ip(5), 0), Local: []int{1, 2}},
			wantExpected: []int{1, 2, 3, 4}, wantWanted: []int{3, 4},
			wantExcluded: map[Reason][]int{ReasonLocal: {1, 2}},
		},
		{
			name:         "releasing, total episodes unknown",
			in:           Input{Series: mon("RELEASING", nil, ip(3), 0)},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2},
		},
		{
			name:         "releasing, first episode not aired yet",
			in:           Input{Series: mon("RELEASING", nil, ip(1), 0)},
			wantExpected: nil, wantWanted: nil,
		},
		{
			name:         "releasing, next airing above known total is capped",
			in:           Input{Series: mon("RELEASING", ip(3), ip(9), 0)},
			wantExpected: []int{1, 2, 3}, wantWanted: []int{1, 2, 3},
		},
		{
			name:         "releasing, next airing unknown falls back to releases",
			in:           Input{Series: mon("RELEASING", nil, nil, 0), MaxSeen: 2},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2}, wantUncertain: true,
		},
		{
			name:         "hiatus behaves like releasing",
			in:           Input{Series: mon("HIATUS", ip(24), ip(4), 0)},
			wantExpected: []int{1, 2, 3}, wantWanted: []int{1, 2, 3},
		},
		{
			name: "not yet released",
			in:   Input{Series: mon("NOT_YET_RELEASED", ip(12), nil, 0), MaxSeen: 3},
		},
		{
			name:         "finished, unknown count uses releases and flags it",
			in:           Input{Series: mon("FINISHED", nil, nil, 0), MaxSeen: 3},
			wantExpected: []int{1, 2, 3}, wantWanted: []int{1, 2, 3}, wantUncertain: true,
		},
		{
			name:          "finished, unknown count and no releases",
			in:            Input{Series: mon("FINISHED", nil, nil, 0)},
			wantUncertain: true,
		},
		{
			name:         "zero episode count counts as unknown",
			in:           Input{Series: mon("FINISHED", ip(0), nil, 0), MaxSeen: 1},
			wantExpected: []int{1}, wantWanted: []int{1}, wantUncertain: true,
		},
		{
			name:         "cancelled uses releases, capped by known total",
			in:           Input{Series: mon("CANCELLED", ip(12), nil, 0), MaxSeen: 6},
			wantExpected: []int{1, 2, 3, 4, 5, 6}, wantWanted: []int{1, 2, 3, 4, 5, 6}, wantUncertain: true,
		},
		{
			name:         "cancelled, releases above total are capped",
			in:           Input{Series: mon("CANCELLED", ip(2), nil, 0), MaxSeen: 6},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2}, wantUncertain: true,
		},
		{
			name: "unknown status yields nothing",
			in:   Input{Series: mon("", ip(12), nil, 0)},
		},
		{
			name:         "in-flight overlap",
			in:           Input{Series: mon("FINISHED", ip(6), nil, 0), Local: []int{1, 2}, InFlight: []int{2, 3, 4}},
			wantExpected: []int{1, 2, 3, 4, 5, 6}, wantWanted: []int{5, 6},
			wantExcluded: map[Reason][]int{ReasonLocal: {1, 2}, ReasonInFlight: {3, 4}},
		},
		{
			name:         "in-flight outside the expected range is ignored",
			in:           Input{Series: mon("RELEASING", nil, ip(3), 0), InFlight: []int{2, 9}},
			wantExpected: []int{1, 2}, wantWanted: []int{1},
			wantExcluded: map[Reason][]int{ReasonInFlight: {2}},
		},
		{
			name: "archived inside the grace period",
			in: Input{Series: mon("FINISHED", ip(3), nil, 0),
				Archived: []Archived{{1, now.Add(-time.Hour)}, {2, now.Add(-47 * time.Hour)}},
				Grace:    48 * time.Hour},
			wantExpected: []int{1, 2, 3}, wantWanted: []int{3},
			wantExcluded: map[Reason][]int{ReasonArchived: {1, 2}},
		},
		{
			name: "archived past the grace period is wanted again",
			in: Input{Series: mon("FINISHED", ip(3), nil, 0),
				Archived: []Archived{{1, now.Add(-49 * time.Hour)}, {2, now.Add(-time.Hour)}},
				Grace:    48 * time.Hour},
			wantExpected: []int{1, 2, 3}, wantWanted: []int{1, 3},
			wantExcluded: map[Reason][]int{ReasonArchived: {2}},
		},
		{
			name: "zero grace disables the archive",
			in: Input{Series: mon("FINISHED", ip(2), nil, 0),
				Archived: []Archived{{1, now}}},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2},
		},
		{
			name: "local wins over in-flight and archived",
			in: Input{Series: mon("FINISHED", ip(1), nil, 0), Local: []int{1}, InFlight: []int{1},
				Archived: []Archived{{1, now}}, Grace: time.Hour},
			wantExpected: []int{1}, wantExcluded: map[Reason][]int{ReasonLocal: {1}},
		},
		{
			name:         "all_missing ignores progress",
			in:           Input{Series: mon("FINISHED", ip(4), nil, 3), Gates: preset(AllMissing)},
			wantExpected: []int{1, 2, 3, 4}, wantWanted: []int{1, 2, 3, 4},
		},
		{
			name:         "after_progress skips watched episodes",
			in:           Input{Series: mon("FINISHED", ip(5), nil, 3), Gates: preset(AfterProgress), Local: []int{4}},
			wantExpected: []int{1, 2, 3, 4, 5}, wantWanted: []int{5},
			wantExcluded: map[Reason][]int{ReasonListProgress: {1, 2, 3}, ReasonLocal: {4}},
		},
		{
			name:         "after_progress with zero progress wants everything",
			in:           Input{Series: mon("RELEASING", nil, ip(3), 0), Gates: preset(AfterProgress)},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2},
		},
		{
			name:         "after_progress with progress beyond aired",
			in:           Input{Series: mon("RELEASING", nil, ip(3), 5), Gates: preset(AfterProgress)},
			wantExpected: []int{1, 2}, wantExcluded: map[Reason][]int{ReasonListProgress: {1, 2}},
		},
		{
			name:         "no gates configured wants everything",
			in:           Input{Series: mon("FINISHED", ip(2), nil, 2)},
			wantExpected: []int{1, 2}, wantWanted: []int{1, 2},
		},
		{
			name: "needing attention wants nothing that is not on disk",
			in: Input{Series: mon("FINISHED", ip(3), nil, 0), Local: []int{1}, InFlight: []int{2},
				Attention: []string{"12 unplaced files"}},
			wantExpected: []int{1, 2, 3},
			wantExcluded: map[Reason][]int{ReasonLocal: {1}, ReasonAttention: {2, 3}},
		},
		{
			name:         "unmonitored wants nothing",
			in:           Input{Series: Series{AiringStatus: "FINISHED", Episodes: ip(2)}},
			wantExpected: []int{1, 2}, wantExcluded: map[Reason][]int{ReasonUnmonitored: {1, 2}},
		},
		{
			// The facts come first for an unmonitored series too: on disk, downloading and
			// recently downloaded episodes say so; only the rest is "unmonitored".
			name: "unmonitored reports local, in flight and archived first",
			in: Input{Series: Series{AiringStatus: "FINISHED", Episodes: ip(4)}, Local: []int{1}, InFlight: []int{2},
				Archived: []Archived{{Episode: 3, At: now.Add(-time.Hour)}}, Grace: DefaultGrace},
			wantExpected: []int{1, 2, 3, 4},
			wantExcluded: map[Reason][]int{ReasonLocal: {1}, ReasonInFlight: {2}, ReasonArchived: {3}, ReasonUnmonitored: {4}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Now = now
			got := Compute(tc.in)
			if !reflect.DeepEqual(got.Expected, tc.wantExpected) {
				t.Errorf("expected = %v, want %v", got.Expected, tc.wantExpected)
			}
			if !reflect.DeepEqual(got.Wanted, tc.wantWanted) {
				t.Errorf("wanted = %v, want %v", got.Wanted, tc.wantWanted)
			}
			if got.UncertainUpperBound != tc.wantUncertain {
				t.Errorf("uncertain = %v, want %v", got.UncertainUpperBound, tc.wantUncertain)
			}
			for _, reason := range []Reason{ReasonLocal, ReasonInFlight, ReasonArchived, ReasonListProgress, ReasonUnmonitored} {
				if g := got.ExcludedBy(reason); !reflect.DeepEqual(g, tc.wantExcluded[reason]) {
					t.Errorf("excluded[%s] = %v, want %v", reason, g, tc.wantExcluded[reason])
				}
			}
			if n := len(got.Wanted) + len(got.Excluded); n != len(got.Expected) {
				t.Errorf("wanted+excluded = %d, expected = %d", n, len(got.Expected))
			}
		})
	}
}

func TestComputeUpperBound(t *testing.T) {
	tests := []struct {
		name string
		s    Series
		want string
	}{
		{"releasing with a count, no next airing episode", mon("RELEASING", ip(12), nil, 0), UpperBoundAiringUnknown},
		{"hiatus without a next airing episode", mon("HIATUS", nil, nil, 0), UpperBoundAiringUnknown},
		{"finished without a count", mon("FINISHED", nil, nil, 0), UpperBoundCountUnknown},
		{"cancelled", mon("CANCELLED", ip(12), nil, 0), UpperBoundCancelled},
		{"finished with a count", mon("FINISHED", ip(12), nil, 0), ""},
		{"releasing with a next airing episode", mon("RELEASING", ip(12), ip(4), 0), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Compute(Input{Series: tc.s, MaxSeen: 5, Now: now})
			if got.UpperBound != tc.want {
				t.Errorf("UpperBound = %q, want %q", got.UpperBound, tc.want)
			}
			if got.UncertainUpperBound != (tc.want != "") {
				t.Errorf("UncertainUpperBound = %v with UpperBound %q", got.UncertainUpperBound, got.UpperBound)
			}
		})
	}
}

func TestWantedRanges(t *testing.T) {
	r := Result{Wanted: []int{1, 2, 3, 5, 7, 8}}
	if got := r.WantedRanges(); got != "1-3, 5, 7-8" {
		t.Errorf("WantedRanges = %q", got)
	}
}

func TestComputeLedger(t *testing.T) {
	in := Input{
		Series: mon("FINISHED", ip(8), nil, 6), Gates: preset(AfterProgress), Now: now, Grace: DefaultGrace,
		Local: []int{1},
		Ledger: map[int]store.EpisodeRecord{
			1: {State: store.EpisodeOnDisk}, 2: {State: store.EpisodeAcquiredRemoved}, 3: {State: store.EpisodeWatched},
			4: {State: store.EpisodeSkipped}, 5: {State: store.EpisodeWanted}, 7: {State: store.EpisodeBlocked},
			8: {State: store.EpisodeUnavailable},
		},
		// 5 was asked for again: neither the policy (progress 6) nor a recent download keeps it out.
		Requested: []int{5},
		Archived:  []Archived{{Episode: 5, At: now.Add(-time.Hour)}},
	}
	res := Compute(in)
	if !reflect.DeepEqual(res.Wanted, []int{5}) || !reflect.DeepEqual(res.Requested, []int{5}) {
		t.Errorf("wanted %v, requested %v", res.Wanted, res.Requested)
	}
	want := map[Reason][]int{
		ReasonLocal: {1}, ReasonAcquiredRemoved: {2}, ReasonWatched: {3}, ReasonSkipped: {4}, ReasonListProgress: {6},
		ReasonBlocked: {7}, ReasonUnavailable: {8},
	}
	for r, eps := range want {
		if got := res.ExcludedBy(r); !reflect.DeepEqual(got, eps) {
			t.Errorf("%s: %v, want %v", r, got, eps)
		}
	}
	// A requested episode that is in flight is not wanted twice.
	in.InFlight = []int{5}
	if res := Compute(in); len(res.Wanted) != 0 || len(res.Requested) != 0 {
		t.Errorf("in flight: wanted %v requested %v", res.Wanted, res.Requested)
	}
}

// An episode on disk is wanted only when the user asked to replace it: then it is
// requested (whatever the gates say) until its replacement is in flight. A series that is
// not monitored or needs attention gets nothing.
func TestComputeReplace(t *testing.T) {
	in := Input{Series: mon("FINISHED", ip(4), nil, 4), Gates: preset(AfterProgress), Now: now, Grace: DefaultGrace,
		Local: []int{1, 2, 3, 4}, Replace: []int{3}}
	res := Compute(in)
	if !reflect.DeepEqual(res.Wanted, []int{3}) || !reflect.DeepEqual(res.Requested, []int{3}) || !reflect.DeepEqual(res.Replace, []int{3}) {
		t.Errorf("wanted %v requested %v replace %v", res.Wanted, res.Requested, res.Replace)
	}
	in.Replace = nil
	if res := Compute(in); len(res.Wanted) != 0 || !reflect.DeepEqual(res.ExcludedBy(ReasonLocal), []int{1, 2, 3, 4}) {
		t.Errorf("without a replacement: wanted %v local %v", res.Wanted, res.ExcludedBy(ReasonLocal))
	}
	in.Replace = []int{3}
	for name, mod := range map[string]func(*Input){
		"in flight": func(in *Input) { in.InFlight = []int{3} },
		// The replacement is downloaded, but the old file is not replaced yet.
		"upgrading": func(in *Input) {
			in.Ledger = map[int]store.EpisodeRecord{3: {Episode: 3, State: store.EpisodeUpgrading}}
		},
		"not monitored": func(in *Input) { in.Series.Monitored = false },
		"attention":     func(in *Input) { in.Attention = []string{"unplaced files"} },
	} {
		c := in
		mod(&c)
		res := Compute(c)
		if len(res.Wanted) != 0 || !reflect.DeepEqual(res.ExcludedBy(ReasonLocal), []int{1, 2, 3, 4}) || !reflect.DeepEqual(res.Replace, []int{3}) {
			t.Errorf("%s: wanted %v local %v replace %v", name, res.Wanted, res.ExcludedBy(ReasonLocal), res.Replace)
		}
	}
	// The user skipped or blocked the episode after asking: no replacement is looked for.
	for _, s := range []store.EpisodeState{store.EpisodeSkipped, store.EpisodeBlocked} {
		c := in
		c.Ledger = map[int]store.EpisodeRecord{3: {Episode: 3, State: s}}
		res := Compute(c)
		if len(res.Wanted) != 0 || len(res.Requested) != 0 || len(res.Replace) != 0 ||
			!reflect.DeepEqual(res.ExcludedBy(ReasonLocal), []int{1, 2, 3, 4}) {
			t.Errorf("%s: wanted %v requested %v replace %v local %v", s, res.Wanted, res.Requested, res.Replace, res.ExcludedBy(ReasonLocal))
		}
	}
}

// An explicit request on a plain missing episode is wanted whatever "Only new" or "Keep
// pace" say; a series set to "Nothing" downloads nothing, not even a request.
func TestComputeRequestAndChoice(t *testing.T) {
	next := now.Add(24 * time.Hour) // episode 8 aired 6 days ago, episode 3 41 days ago
	s := mon("RELEASING", ip(12), ip(9), 2)
	s.NextAiringAt, s.ListStatus = &next, "CURRENT"
	nothing, err := gates.SeriesChoicePatch(gates.SeriesNothing)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		preset string
		patch  gates.Patch
		wanted []int
	}{
		{"only new", gates.DownloadNewOnly, nil, []int{3, 7, 8}},
		{"keep pace", gates.DownloadKeepPace, nil, []int{3, 4, 5}},
		{"nothing", gates.DownloadAllMissing, nothing, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := gates.ApplyDownloadPreset(gates.Default(), tc.preset)
			if err == nil && tc.patch != nil {
				cfg, err = cfg.Apply(tc.patch)
			}
			if err != nil {
				t.Fatal(err)
			}
			res := Compute(Input{Series: s, Gates: cfg, Now: now, Grace: DefaultGrace, Local: []int{1, 2},
				Ledger: map[int]store.EpisodeRecord{3: {State: store.EpisodeWanted, Actor: "user"}}, Requested: []int{3}})
			if !reflect.DeepEqual(res.Wanted, tc.wanted) {
				t.Errorf("wanted %v, want %v (excluded %v)", res.Wanted, tc.wanted, res.Excluded)
			}
			if wantReq := tc.wanted != nil; wantReq != reflect.DeepEqual(res.Requested, []int{3}) {
				t.Errorf("requested %v", res.Requested)
			}
		})
	}
}
