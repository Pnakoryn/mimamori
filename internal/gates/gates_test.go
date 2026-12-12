// SPDX-License-Identifier: GPL-3.0-or-later

package gates

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

var now = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

func ip(n int) *int { return &n }

func eps(from, to int) []int {
	var out []int
	for e := from; e <= to; e++ {
		out = append(out, e)
	}
	return out
}

func on(t *testing.T, p Patch) Config {
	t.Helper()
	c, err := Default().Apply(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// vetoed maps the vetoed episodes to "gate: detail".
func vetoed(o Outcome) map[int]string {
	out := map[int]string{}
	for _, v := range o.Vetoes {
		out[v.Episode] = string(v.Gate) + ": " + v.Detail
	}
	return out
}

func TestDefaultIsAllMissing(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if PresetOf(c) != PresetAllMissing || c.Summary() != "ledger" {
		t.Errorf("preset %s, summary %q", PresetOf(c), c.Summary())
	}
	o := c.Evaluate(Facts{Series: Series{Progress: 5}, Now: now}, eps(1, 4))
	if !reflect.DeepEqual(o.Allowed, eps(1, 4)) || len(o.Vetoes) != 0 {
		t.Errorf("default chain %+v", o)
	}
}

func TestChainIsTheDefaultOrder(t *testing.T) {
	if got := (Config{}).Chain(); !reflect.DeepEqual(got, DefaultOrder) || got[len(got)-1] != LookAhead {
		t.Errorf("chain %v", got)
	}
	if !(Config{}).Enabled(Ledger) {
		t.Error("the ledger gate must always be on")
	}
}

func TestValidate(t *testing.T) {
	for name, p := range map[string]Patch{
		"list status":   {"list_status": map[string]any{"statuses": []any{"current"}}},
		"offset":        {"list_progress": map[string]any{"offset": -1}},
		"days":          {"air_date": map[string]any{"enabled": true, "days": 0}},
		"look-ahead":    {"look_ahead": map[string]any{"enabled": true, "max": 0}},
		"caps":          {"run_caps": map[string]any{"per_day": -2}},
		"unknown gate":  {"bogus": map[string]any{"enabled": true}},
		"unknown field": {"look_ahead": map[string]any{"maximum": 3}},
		"wrong type":    {"look_ahead": map[string]any{"max": "three"}},
	} {
		if _, err := Default().Apply(p); err == nil {
			t.Errorf("%s: %v accepted", name, p)
		}
	}
}

func TestPatchLayers(t *testing.T) {
	file := on(t, Patch{"look_ahead": map[string]any{"max": 5}})
	global := Patch{"look_ahead": map[string]any{"enabled": true}, "air_date": map[string]any{"days": 7}}
	series := Patch{"look_ahead": map[string]any{"max": 2}, "list_progress": map[string]any{"enabled": true}}
	c, err := file.Apply(global)
	if err == nil {
		c, err = c.Apply(series)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !c.LookAhead.Enabled || c.LookAhead.Max != 2 || c.AirDate.Days != 7 || c.AirDate.Enabled || !c.ListProgress.Enabled {
		t.Errorf("resolved %+v", c)
	}
	if file.LookAhead.Enabled || file.AirDate.Days != 14 {
		t.Error("Apply changed the base")
	}
	// Apply never shares slices with the base.
	c2, _ := file.Apply(Patch{"list_status": map[string]any{"statuses": []any{"COMPLETED"}}})
	c2.ListStatus.Statuses[0] = "X"
	if file.ListStatus.Statuses[0] == "X" {
		t.Error("Apply shares slices with the base")
	}

	// Merge: objects merge, null removes, emptied objects go.
	m := Merge(global, Patch{"look_ahead": map[string]any{"enabled": nil, "max": 4}, "air_date": nil})
	if !reflect.DeepEqual(m, Patch{"look_ahead": map[string]any{"max": 4}}) {
		t.Errorf("merge %v", m)
	}
	if m := Merge(Patch{"air_date": map[string]any{"days": 3}}, Patch{"air_date": map[string]any{"days": nil}}); m != nil {
		t.Errorf("emptied merge %v", m)
	}
	if !reflect.DeepEqual(global["air_date"], map[string]any{"days": 7}) {
		t.Error("Merge changed its input")
	}

	// Diff is the inverse: base + Diff(base, c) = c, with only what differs.
	d := Diff(file, c)
	if _, ok := d["ledger"]; ok {
		t.Errorf("diff carries unchanged gates: %v", d)
	}
	back, err := file.Apply(d)
	if err != nil || !reflect.DeepEqual(back, c) {
		t.Errorf("file + diff = %+v (%v), want %+v", back, err, c)
	}
	if Diff(file, file) != nil {
		t.Error("diff of equal configs is not empty")
	}
	// An empty list and none at all are the same.
	empty := file
	empty.ListStatus.Statuses = []string{}
	file.ListStatus.Statuses = nil
	if Diff(file, empty) != nil {
		t.Error("[] and nil differ")
	}
}

func TestParsePatch(t *testing.T) {
	for _, in := range []string{"", " null ", "{}"} {
		if p, err := ParsePatch([]byte(in)); err != nil || len(p) != 0 {
			t.Errorf("%q: %v %v", in, p, err)
		}
	}
	if _, err := ParsePatch([]byte("[1]")); err == nil {
		t.Error("array accepted")
	}
	p, err := ParsePatch([]byte(`{"air_date":{"enabled":true}}`))
	if err != nil || string(p.JSON()) != `{"air_date":{"enabled":true}}` {
		t.Errorf("%v %s", err, p.JSON())
	}
	if err := CheckSeries(Patch{"run_caps": map[string]any{"per_run": 1}}); err == nil {
		t.Error("run caps accepted per series")
	}
}

func TestPresets(t *testing.T) {
	for _, name := range []string{PresetAllMissing, PresetAfterProgress} {
		p, err := PresetPatch(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := PresetOf(on(t, p)); got != name {
			t.Errorf("preset %s gives %s", name, got)
		}
	}
	if PresetOf(on(t, Patch{"list_progress": map[string]any{"enabled": true, "offset": 1}})) != PresetCustom {
		t.Error("an offset is not custom")
	}
	if _, err := PresetPatch("sometimes"); err == nil {
		t.Error("unknown preset accepted")
	}
}

func TestLedgerGate(t *testing.T) {
	f := Facts{Ledger: map[int]store.EpisodeRecord{
		1: {State: store.EpisodeAcquiredRemoved}, 2: {State: store.EpisodeWatched}, 3: {State: store.EpisodeSkipped},
		4: {State: store.EpisodeBlocked}, 5: {State: store.EpisodeUnavailable}, 6: {State: store.EpisodeWanted},
		7: {State: store.EpisodeOnDisk},
	}}
	o := Default().Evaluate(f, eps(1, 8))
	if !reflect.DeepEqual(o.Allowed, []int{6, 7, 8}) {
		t.Errorf("allowed %v", o.Allowed)
	}
	if v := o.Vetoes[0]; v.Code != "acquired_removed" || v.Gate != Ledger || v.Detail != RemovedWords {
		t.Errorf("veto %+v", v)
	}
}

func TestListStatusGate(t *testing.T) {
	c := on(t, Patch{"list_status": map[string]any{"enabled": true}})
	for _, tc := range []struct {
		list, airing, veto string
	}{
		{"CURRENT", "FINISHED", ""},
		{"PAUSED", "RELEASING", "list status PAUSED does not download"},
		{"PLANNING", "RELEASING", ""},
		{"PLANNING", "FINISHED", "list status PLANNING downloads only while the show airs"},
		{"", "RELEASING", "not on the list"},
	} {
		o := c.Evaluate(Facts{Series: Series{ListStatus: tc.list, AiringStatus: tc.airing}}, []int{1, 2})
		got := ""
		if len(o.Vetoes) == 2 {
			got = o.Vetoes[0].Detail
		}
		if got != tc.veto || (tc.veto == "" && len(o.Allowed) != 2) {
			t.Errorf("%s/%s: %+v", tc.list, tc.airing, o)
		}
	}
	c2 := on(t, Patch{"list_status": map[string]any{"enabled": true, "planning_only_airing": false}})
	if o := c2.Evaluate(Facts{Series: Series{ListStatus: "PLANNING", AiringStatus: "FINISHED"}}, []int{1}); len(o.Allowed) != 1 {
		t.Errorf("planning without the airing rule: %+v", o)
	}
}

func TestFormatGate(t *testing.T) {
	c := on(t, Patch{"format": map[string]any{"enabled": true, "ova": false, "movies": false}})
	for format, allowed := range map[string]bool{"TV": true, "SPECIAL": true, "OVA": false, "MOVIE": false, "ONA": true} {
		o := c.Evaluate(Facts{Series: Series{Format: format}}, []int{1})
		if (len(o.Allowed) == 1) != allowed {
			t.Errorf("%s: %+v", format, o)
		}
	}
	if o := c.Evaluate(Facts{Series: Series{Format: "OVA"}}, []int{1}); o.Vetoes[0].Detail != "OVAs are turned off" {
		t.Errorf("detail %q", o.Vetoes[0].Detail)
	}
}

func TestListProgressGate(t *testing.T) {
	c := on(t, Patch{"list_progress": map[string]any{"enabled": true}})
	o := c.Evaluate(Facts{Series: Series{Progress: 3}}, eps(1, 5))
	if !reflect.DeepEqual(o.Allowed, []int{4, 5}) || vetoed(o)[3] != "list_progress: at or before list progress 3" {
		t.Errorf("%+v", o)
	}
	c = on(t, Patch{"list_progress": map[string]any{"enabled": true, "offset": 1}})
	o = c.Evaluate(Facts{Series: Series{Progress: 3}}, eps(1, 5))
	if !reflect.DeepEqual(o.Allowed, []int{3, 4, 5}) || !strings.Contains(vetoed(o)[1], "keeping 1 watched") {
		t.Errorf("offset: %+v", o)
	}
	if o := c.Evaluate(Facts{Series: Series{Progress: 1}}, eps(1, 2)); len(o.Vetoes) != 0 {
		t.Errorf("offset above progress: %+v", o)
	}
}

func TestAirDateGate(t *testing.T) {
	c := on(t, Patch{"air_date": map[string]any{"enabled": true, "days": 14}})
	next := now.Add(2 * 24 * time.Hour)
	// RELEASING, next episode 6 in two days: 5 aired 5 days ago, 4 twelve, 3 nineteen.
	s := Series{AiringStatus: "RELEASING", NextAiringEp: ip(6), NextAiringAt: &next}
	o := c.Evaluate(Facts{Series: s, Now: now}, eps(1, 5))
	if !reflect.DeepEqual(o.Allowed, []int{4, 5}) || vetoed(o)[3] != "air_date: aired more than 14 days ago" {
		t.Errorf("schedule: %+v", o)
	}
	// Without a schedule the first release seen tells; no release, no air date.
	f := Facts{Series: Series{AiringStatus: "FINISHED"}, Now: now,
		FirstSeen: map[int]time.Time{1: now.Add(-400 * 24 * time.Hour), 2: now.Add(-time.Hour)}}
	o = c.Evaluate(f, eps(1, 3))
	if !reflect.DeepEqual(o.Allowed, []int{2}) || !strings.Contains(vetoed(o)[3], "air date unknown") {
		t.Errorf("first seen: %+v", o)
	}
	if at, ok := AiredAt(s, 7, nil); ok {
		t.Errorf("an episode after the next one aired at %v", at)
	}
}

func TestLookAheadGate(t *testing.T) {
	c := on(t, Patch{"look_ahead": map[string]any{"enabled": true, "max": 3}})
	// Progress 2; 3 is on disk, 4 on the way: room for one more (5).
	f := Facts{Series: Series{Progress: 2}, OnDisk: []int{1, 3}, InFlight: []int{4}}
	o := c.Evaluate(f, []int{2, 5, 6, 7})
	if !reflect.DeepEqual(o.Allowed, []int{2, 5}) || !strings.Contains(vetoed(o)[6], "3 unwatched episodes") {
		t.Errorf("%+v", o)
	}
	// An episode asked for again fills the buffer too.
	f.Requested = []int{5}
	if o := c.Evaluate(f, []int{6}); len(o.Allowed) != 0 {
		t.Errorf("requested not counted: %+v", o)
	}
}

// The chain order decides which gate reports an episode, and the look-ahead limit counts
// only what the gates before it let through.
func TestChainComposes(t *testing.T) {
	f := Facts{Series: Series{Progress: 0}, Ledger: map[int]store.EpisodeRecord{1: {State: store.EpisodeSkipped}}}
	p := Patch{"look_ahead": map[string]any{"enabled": true, "max": 2}}
	o := on(t, p).Evaluate(f, eps(1, 4))
	if !reflect.DeepEqual(o.Allowed, []int{2, 3}) || vetoed(o)[1] != "ledger: skipped" {
		t.Errorf("default order: %+v", o)
	}
	if !slices.IsSortedFunc(o.Vetoes, func(a, b Veto) int { return a.Episode - b.Episode }) {
		t.Error("vetoes are not in episode order")
	}
}

func TestRunCapsAllowance(t *testing.T) {
	for _, tc := range []struct {
		caps     RunCapsGate
		added, n int
		why      string
	}{
		{RunCapsGate{}, 10, -1, ""},
		{RunCapsGate{Enabled: true}, 10, -1, ""},
		{RunCapsGate{Enabled: true, PerRun: 3}, 10, 3, "per run"},
		{RunCapsGate{Enabled: true, PerDay: 5}, 3, 2, "per 24 hours (3 added)"},
		{RunCapsGate{Enabled: true, PerRun: 3, PerDay: 5}, 0, 3, "per run"},
		{RunCapsGate{Enabled: true, PerRun: 3, PerDay: 5}, 4, 1, "per 24 hours"},
		{RunCapsGate{Enabled: true, PerDay: 5}, 9, 0, "per 24 hours"},
	} {
		n, why := tc.caps.Allowance(tc.added)
		if n != tc.n || !strings.Contains(why, tc.why) {
			t.Errorf("%+v with %d added: %d %q", tc.caps, tc.added, n, why)
		}
	}
}

// Skipped and blocked episodes say who decided and why; a blocked episode is held back
// even when the ledger gate is off or does not list the state.
func TestLedgerSkipBlockReasons(t *testing.T) {
	f := Facts{Ledger: map[int]store.EpisodeRecord{
		1: {State: store.EpisodeSkipped, Actor: "user", Reason: "not interested"},
		2: {State: store.EpisodeBlocked, Actor: "user", Reason: "recap"},
		3: {State: store.EpisodeBlocked, Actor: "user"},
		4: {State: store.EpisodeAcquiredRemoved, Actor: "library", Reason: "removed_by_user"},
	}}
	o := on(t, nil).Evaluate(f, eps(1, 5))
	v := vetoed(o)
	if v[1] != "ledger: skipped (user: not interested)" || v[2] != "ledger: blocked (user: recap)" ||
		v[3] != "ledger: blocked (user)" || v[4] != "ledger: "+RemovedWords || !reflect.DeepEqual(o.Allowed, []int{5}) {
		t.Errorf("%+v", o)
	}
	// The ledger gate is not configurable: a patch that tries is refused.
	for _, p := range []Patch{
		{"ledger": map[string]any{"enabled": false}},
		{"order": []any{"look_ahead", "ledger"}},
	} {
		if _, err := Default().Apply(p); err == nil {
			t.Errorf("%v: accepted", p)
		}
	}
}
