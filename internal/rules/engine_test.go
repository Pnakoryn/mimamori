// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const mib = 1 << 20

var testPrefs = config.Preferences{
	Groups:     []string{"SubsPlease", "Erai-raws", "ASW"},
	Resolution: []string{"1080p", "720p"},
}

// cand is an identified single episode 5 of series 1.
func cand(hash, group string, res int) Candidate {
	eps := &release.Episodes{First: 5, Last: 5}
	return Candidate{
		Release: source.Release{
			Source: "nyaa", InfoHash: hash, Size: 1400 * mib, Seeders: 10,
			Title: fmt.Sprintf("[%s] Show - 05 (%dp).mkv", group, res),
		},
		Info:  release.Info{Title: "Show", Group: group, Resolution: res, Version: 1, Episodes: eps, Extension: "mkv"},
		Match: recognition.Match{SeriesID: 1, Episodes: eps, Confidence: 0.97, Identified: true, Method: recognition.MethodExact},
	}
}

func globalGroups(names ...string) []store.GroupPriority {
	var out []store.GroupPriority
	for i, n := range names {
		out = append(out, store.GroupPriority{Group: n, Rank: i + 1})
	}
	return out
}

func newEngine(t *testing.T, rs []store.Rule, gs []store.GroupPriority) *Engine {
	t.Helper()
	e, err := New(rs, gs, DefaultRanking(testPrefs.Resolution))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func defaultEngine(t *testing.T) *Engine {
	return newEngine(t, DefaultRules(), globalGroups(testPrefs.Groups...))
}

// winner returns the hash ranked first in the bucket of cands[0].
func winner(t *testing.T, cands []Candidate, res []Result) string {
	t.Helper()
	for i, r := range res {
		if r.Rank == 1 && r.Bucket == res[0].Bucket {
			return cands[i].Release.InfoHash
		}
	}
	t.Fatalf("no winner: %+v", res)
	return ""
}

func hasReason(r Result, sub string) bool {
	return slices.ContainsFunc(r.Reasons, func(s string) bool { return strings.Contains(s, sub) })
}

func TestSubsPleaseBeatsEraiRaws(t *testing.T) {
	e := defaultEngine(t)
	erai := cand("erai", "Erai-raws", 1080)
	erai.Release.Seeders, erai.Release.Trusted, erai.Info.Version = 500, true, 2
	cands := []Candidate{erai, cand("sp", "SubsPlease", 1080)}
	res := e.Evaluate(cands)
	if w := winner(t, cands, res); w != "sp" {
		t.Fatalf("winner = %s, results %+v", w, res)
	}
	want := "ranked 2nd of 2: group rank 2 vs 1 (Erai-raws vs SubsPlease)"
	if res[0].Reasons[0] != want || res[0].Verdict() != store.VerdictSkipped {
		t.Fatalf("erai reasons = %q, verdict %s", res[0].Reasons, res[0].Verdict())
	}
	if res[1].Reasons[0] != "ranked 1st of 2: group rank 1 vs 2 (SubsPlease vs Erai-raws)" || res[1].Verdict() != store.VerdictPicked {
		t.Fatalf("sp reasons = %q", res[1].Reasons)
	}
}

func TestV2BeatsV1(t *testing.T) {
	e := defaultEngine(t)
	v1, v2 := cand("v1", "SubsPlease", 1080), cand("v2", "SubsPlease", 1080)
	v1.Release.Seeders, v2.Info.Version = 300, 2
	cands := []Candidate{v1, v2}
	res := e.Evaluate(cands)
	if w := winner(t, cands, res); w != "v2" {
		t.Fatalf("winner = %s", w)
	}
	if res[0].Reasons[0] != "ranked 2nd of 2: version v1 vs v2" {
		t.Fatalf("reasons = %q", res[0].Reasons)
	}
}

func TestSeriesGroupOverride(t *testing.T) {
	gs := append(globalGroups("SubsPlease", "Erai-raws"), store.GroupPriority{Group: "erai-RAWS", Rank: 1, SeriesID: 1})
	e := newEngine(t, DefaultRules(), gs)

	cands := []Candidate{cand("sp", "SubsPlease", 1080), cand("erai", "Erai-raws", 1080)}
	res := e.Evaluate(cands)
	if w := winner(t, cands, res); w != "erai" {
		t.Fatalf("series 1 winner = %s", w)
	}
	if res[0].Reasons[0] != "ranked 2nd of 2: group rank 2 vs 1 (SubsPlease vs Erai-raws, series list)" {
		t.Fatalf("reasons = %q", res[0].Reasons)
	}

	// Another series still follows the global list.
	for i := range cands {
		cands[i].Match.SeriesID = 2
	}
	res = e.Evaluate(cands)
	if w := winner(t, cands, res); w != "sp" {
		t.Fatalf("series 2 winner = %s", w)
	}
}

func TestRankingOrder(t *testing.T) {
	e := defaultEngine(t)
	mk := func(hash, group string, res int, f func(c *Candidate)) Candidate {
		c := cand(hash, group, res)
		if f != nil {
			f(&c)
		}
		return c
	}
	// Expected order, best first; each differs from the next in exactly one criterion
	// that decides.
	order := []Candidate{
		mk("a", "SubsPlease", 1080, func(c *Candidate) { c.Info.Version = 2 }),
		mk("b", "SubsPlease", 1080, func(c *Candidate) { c.Release.Trusted = true }),
		mk("c", "SubsPlease", 1080, func(c *Candidate) { c.Release.Seeders = 50 }),
		mk("d", "SubsPlease", 1080, nil),
		mk("e", "SubsPlease", 1080, func(c *Candidate) { c.Release.Size = 4000 * mib }),
		mk("f", "SubsPlease", 720, nil),
		mk("g", "SubsPlease", 480, nil),
		mk("h", "Erai-raws", 1080, func(c *Candidate) { c.Info.Version = 3 }),
		mk("i", "Unknown", 1080, nil),
		mk("j", "", 1080, nil),
	}
	cands := slices.Clone(order)
	slices.Reverse(cands)
	res := e.Evaluate(cands)
	got := make([]string, len(cands))
	for i, r := range res {
		if !r.Accepted {
			t.Fatalf("%s rejected: %q", cands[i].Release.InfoHash, r.Reasons)
		}
		got[r.Rank-1] = cands[i].Release.InfoHash
	}
	if strings.Join(got, "") != "abcdefghij" {
		t.Fatalf("order = %v", got)
	}
	reasons := map[string]string{}
	for i, r := range res {
		reasons[cands[i].Release.InfoHash] = r.Reasons[0]
	}
	for hash, want := range map[string]string{
		"a": "ranked 1st of 10: version v2 vs v1",
		"b": "ranked 2nd of 10: version v1 vs v2",
		"c": "ranked 3rd of 10: not trusted vs trusted",
		"d": "ranked 4th of 10: seeders 10 vs 50",
		"e": "ranked 5th of 10: size per episode 3.9 GiB vs 1.4 GiB (median 1.4 GiB)",
		"g": "ranked 7th of 10: resolution 480p vs 720p (preference unlisted vs 2)",
		"i": "ranked 9th of 10: group rank unlisted vs 2 (Unknown vs Erai-raws)",
		"j": "ranked 10th of 10: tie on every criterion, ordered by info hash",
	} {
		if reasons[hash] != want {
			t.Errorf("%s: %q, want %q", hash, reasons[hash], want)
		}
	}
}

func TestBuckets(t *testing.T) {
	e := defaultEngine(t)
	ep6 := cand("ep6", "Erai-raws", 1080)
	ep6.Match.Episodes = &release.Episodes{First: 6, Last: 6}
	other := cand("other", "Erai-raws", 1080)
	other.Match.SeriesID = 2
	batch := cand("batch", "Erai-raws", 1080)
	batch.Info.IsBatch = true
	cands := []Candidate{cand("sp", "SubsPlease", 1080), ep6, other, batch}
	for i, r := range e.Evaluate(cands) {
		if r.Rank != 1 || r.Of != 1 || r.Reasons[0] != "ranked 1st of 1" {
			t.Errorf("%s: %+v", cands[i].Release.InfoHash, r)
		}
	}
}

func TestDefaultRules(t *testing.T) {
	e := defaultEngine(t)
	cases := []struct {
		name   string
		edit   func(c *Candidate)
		reason string // "" means accepted
	}{
		{"plain", func(*Candidate) {}, ""},
		{"remake", func(c *Candidate) { c.Release.Remake = true }, "rejected: remake (release.remake true)"},
		{"xvid", func(c *Candidate) { c.Release.Title = "[Old] Show - 05 [XviD].avi" }, "rejected: bad keyword"},
		{"lq", func(c *Candidate) { c.Release.Title = "[Old] Show - 05 [480p LQ]" }, "rejected: bad keyword"},
		{"sd in brackets", func(c *Candidate) { c.Release.Title = "[Old] Show - 05 (SD)" }, "rejected: bad keyword"},
		{"sd in title", func(c *Candidate) { c.Release.Title = "[SubsPlease] SD Gundam World Heroes - 05 (1080p)" }, ""},
		{"unidentified", func(c *Candidate) { c.Match.Identified, c.Match.Confidence = false, 0.75 },
			"rejected: unidentified or low confidence (match.identified false)"},
		{"no seeders", func(c *Candidate) { c.Release.Seeders = 0 }, "rejected: below min seeders (release.seeders 0 < 1)"},
		{"tiny", func(c *Candidate) { c.Release.Size = 10 * mib },
			"rejected: episode too small (release.size_per_episode 10.0 MiB > 0 B, release.size_per_episode 10.0 MiB < 50.0 MiB)"},
		{"huge", func(c *Candidate) { c.Release.Size = 20 << 30 }, "rejected: episode too large"},
		{"big batch", func(c *Candidate) {
			c.Release.Size, c.Info.IsBatch = 30<<30, true
			c.Match.Episodes = &release.Episodes{First: 1, Last: 12}
		}, ""},
		{"pack of unknown length", func(c *Candidate) {
			c.Release.Size, c.Info.IsBatch, c.Match.Episodes, c.Info.Episodes = 30<<30, true, nil, nil
		}, ""},
		{"pack of known length", func(c *Candidate) {
			c.Release.Size, c.Info.IsBatch, c.Match.Episodes, c.Info.Episodes = 30<<30, true, nil, nil
			c.Series = &store.Series{ID: 1, Episodes: ptr(1)}
		}, "rejected: episode too large"},
	}
	for _, tc := range cases {
		c := cand("x", "SubsPlease", 1080)
		tc.edit(&c)
		r := e.Evaluate([]Candidate{c})[0]
		switch {
		case tc.reason == "" && !r.Accepted:
			t.Errorf("%s: rejected: %q", tc.name, r.Reasons)
		case tc.reason != "" && (r.Accepted || !hasReason(r, tc.reason)):
			t.Errorf("%s: %q, want %q", tc.name, r.Reasons, tc.reason)
		case tc.reason != "" && r.Verdict() != store.VerdictRejected:
			t.Errorf("%s: verdict %s", tc.name, r.Verdict())
		}
	}

	// Every matching discard rule is reported.
	c := cand("x", "SubsPlease", 1080)
	c.Release.Remake, c.Release.Seeders = true, 0
	if r := e.Evaluate([]Candidate{c})[0]; len(r.Reasons) != 2 {
		t.Fatalf("reasons = %q", r.Reasons)
	}
}

func ptr[T any](v T) *T { return &v }

func cond(f string, op Op, v string) store.RuleCondition {
	return store.RuleCondition{Field: f, Op: string(op), Value: v}
}

func TestSelectAllowList(t *testing.T) {
	rs := append(DefaultRules(), store.Rule{
		Name: "only SubsPlease", Enabled: true, Action: "select", Match: "all", Scope: []int64{1},
		Conditions: []store.RuleCondition{cond("episode.group", OpEq, "subsplease")},
	})
	e := newEngine(t, rs, nil)
	cands := []Candidate{cand("sp", "SubsPlease", 1080), cand("erai", "Erai-raws", 1080)}
	res := e.Evaluate(cands)
	if !res[0].Accepted || !hasReason(res[0], `selected: only SubsPlease (episode.group "SubsPlease" = "subsplease")`) {
		t.Fatalf("sp = %+v", res[0])
	}
	if res[1].Accepted || res[1].Reasons[0] != "rejected: not selected by any select rule" {
		t.Fatalf("erai = %+v", res[1])
	}
	// Discard wins over select.
	cands[0].Release.Remake = true
	if res := e.Evaluate(cands); res[0].Accepted {
		t.Fatal("selected remake accepted")
	}
	// Out of scope, no allow-list.
	for i := range cands {
		cands[i].Match.SeriesID = 2
	}
	if res := e.Evaluate(cands); !res[1].Accepted {
		t.Fatalf("series 2 erai = %+v", res[1])
	}
}

func TestPrefer(t *testing.T) {
	strong := store.Rule{
		Name: "Judas for series 1", Enabled: true, Action: "prefer", Scope: []int64{1},
		Conditions: []store.RuleCondition{cond("episode.group", OpEq, "Judas")},
	}
	soft := store.Rule{
		Name: "HEVC", Enabled: true, Action: "prefer", Priority: 1,
		Conditions: []store.RuleCondition{cond("episode.video", OpContains, "hevc")},
	}
	e := newEngine(t, []store.Rule{strong, soft}, globalGroups("SubsPlease", "Erai-raws"))

	// Strong: rejects non-matching ones even when nothing matches.
	cands := []Candidate{cand("sp", "SubsPlease", 1080), cand("erai", "Erai-raws", 1080)}
	for _, r := range e.Evaluate(cands) {
		if r.Accepted || r.Reasons[0] != `rejected: Judas for series 1 not met (episode.group "SubsPlease" = "Judas")` &&
			r.Reasons[0] != `rejected: Judas for series 1 not met (episode.group "Erai-raws" = "Judas")` {
			t.Fatalf("strong prefer: %+v", r)
		}
	}

	// Soft: outranks the group list but never rejects.
	for i := range cands {
		cands[i].Match.SeriesID = 2
	}
	cands[1].Info.VideoTerms = []string{"HEVC", "10bit"}
	res := e.Evaluate(cands)
	if w := winner(t, cands, res); w != "erai" {
		t.Fatalf("winner = %s", w)
	}
	if res[0].Reasons[0] != `ranked 2nd of 2: prefer rule "HEVC" not matched vs matched` {
		t.Fatalf("reasons = %q", res[0].Reasons)
	}
	if !hasReason(res[1], `preferred: HEVC (episode.video "HEVC 10bit" contains "hevc")`) {
		t.Fatalf("reasons = %q", res[1].Reasons)
	}
}

func TestDisabledRuleIgnored(t *testing.T) {
	rs := DefaultRules()
	rs[0].Enabled = false // remake
	e := newEngine(t, rs, nil)
	c := cand("x", "SubsPlease", 1080)
	c.Release.Remake = true
	if r := e.Evaluate([]Candidate{c})[0]; !r.Accepted {
		t.Fatalf("disabled rule applied: %q", r.Reasons)
	}
}

func TestCustomRanking(t *testing.T) {
	rk := Ranking{Criteria: []Criterion{CritSeeders, CritGroup}, Resolutions: []string{"1080p"}}
	e, err := New(nil, globalGroups("SubsPlease"), rk)
	if err != nil {
		t.Fatal(err)
	}
	erai := cand("erai", "Erai-raws", 1080)
	erai.Release.Seeders = 99
	cands := []Candidate{cand("sp", "SubsPlease", 1080), erai}
	if w := winner(t, cands, e.Evaluate(cands)); w != "erai" {
		t.Fatalf("winner = %s", w)
	}
}

func TestOperators(t *testing.T) {
	c := cand("x", "Erai-raws", 1080)
	c.Info.VideoTerms = []string{"HEVC"}
	c.Local = &Local{Group: "SubsPlease", Resolution: 720, Version: 1}
	c.Series = &store.Series{ID: 1, Format: "TV", ListStatus: "CURRENT", Progress: 4}
	cases := []struct {
		c    store.RuleCondition
		want bool
	}{
		{cond("episode.group", OpEq, "ERAI-RAWS"), true},
		{cond("episode.group", OpNe, "erai-raws"), false},
		{cond("episode.group", OpBegins, "erai"), true},
		{cond("episode.group", OpEnds, "RAWS"), true},
		{cond("release.title", OpContains, "show - 05"), true},
		{cond("release.title", OpNotContains, "batch"), true},
		{cond("release.title", OpRegex, `^\[Erai`), true},
		{cond("release.title", OpRegex, `^\[erai`), false},
		{cond("episode.resolution", OpGe, "1080"), true},
		{cond("episode.resolution", OpGt, "1080"), false},
		{cond("episode.resolution", OpLe, "720"), false},
		{cond("release.size", OpLt, "1.5 GiB"), true},
		{cond("release.size", OpGt, "1.4GB"), true},
		{cond("release.trusted", OpNe, "true"), true},
		{cond("local.available", OpEq, "true"), true},
		{cond("local.resolution", OpLt, "1080"), true},
		{cond("local.group", OpEq, "subsplease"), true},
		{cond("series.list_status", OpEq, "current"), true},
		{cond("series.progress", OpEq, "4"), true},
		{cond("series.id", OpEq, "1"), true},
		{cond("episode.number", OpEq, "5"), true},
		{cond("episode.count", OpEq, "1"), true},
		{cond("match.confidence", OpGe, "0.8"), true},
		{cond("match.method", OpEq, "exact"), true},
		{cond("episode.extension", OpEq, "MKV"), true},
		{cond("episode.type", OpEq, "tv"), true},
	}
	for _, tc := range cases {
		r, err := Compile(store.Rule{Name: "t", Action: "discard", Conditions: []store.RuleCondition{tc.c}})
		if err != nil {
			t.Fatalf("%+v: %v", tc.c, err)
		}
		if got, _ := r.matches(&c); got != tc.want {
			t.Errorf("%+v = %v, want %v", tc.c, got, tc.want)
		}
	}

	anyRule := store.Rule{Name: "any", Action: "discard", Match: "any", Conditions: []store.RuleCondition{
		cond("release.remake", OpEq, "true"), cond("episode.group", OpEq, "Erai-raws"),
	}}
	r, _ := Compile(anyRule)
	if ok, why := r.matches(&c); !ok || len(why) != 1 {
		t.Fatalf("any = %v %q", ok, why)
	}
	anyRule.Match = "all"
	r, _ = Compile(anyRule)
	if ok, why := r.matches(&c); ok || why[0] != "release.remake false" {
		t.Fatalf("all = %v %q", ok, why)
	}
}

func TestInvalidRules(t *testing.T) {
	good := []store.RuleCondition{cond("release.remake", OpEq, "true")}
	for name, r := range map[string]store.Rule{
		"no name":       {Action: "discard", Conditions: good},
		"bad action":    {Name: "x", Action: "keep", Conditions: good},
		"bad match":     {Name: "x", Action: "discard", Match: "some", Conditions: good},
		"no conditions": {Name: "x", Action: "discard"},
		"bad field":     {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.colour", OpEq, "x")}},
		"op for kind":   {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.seeders", OpContains, "1")}},
		"bool op":       {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.remake", OpGt, "1")}},
		"bad regex":     {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.title", OpRegex, "(")}},
		"bad number":    {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.seeders", OpLt, "few")}},
		"bad size":      {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.size", OpLt, "1 parsec")}},
		"bad bool":      {Name: "x", Action: "discard", Conditions: []store.RuleCondition{cond("release.remake", OpEq, "maybe")}},
	} {
		if err := Validate(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := New([]store.Rule{r}, nil, DefaultRanking(nil)); err == nil {
			t.Errorf("%s: New accepted", name)
		}
	}
	for name, rk := range map[string]Ranking{
		"unknown":    {Criteria: []Criterion{"age"}},
		"duplicate":  {Criteria: []Criterion{CritGroup, CritGroup}},
		"resolution": {Resolutions: []string{"big"}},
	} {
		if _, err := New(nil, nil, rk); err == nil {
			t.Errorf("ranking %s: accepted", name)
		}
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 112: "112th"} {
		if got := ordinal(in); got != want {
			t.Errorf("ordinal(%d) = %s", in, got)
		}
	}
	for in, want := range map[string]int{"1080p": 1080, "720": 720, "4K": 2160, "480i": 480} {
		if got, err := ParseResolution(in); err != nil || got != want {
			t.Errorf("ParseResolution(%q) = %d, %v", in, got, err)
		}
	}
	if _, err := ParseResolution("p"); err == nil {
		t.Error("ParseResolution(p) accepted")
	}
	if !slices.IsSorted(Fields()) || !slices.Contains(Fields(), "release.size_per_episode") {
		t.Error("Fields")
	}
}

func TestGroupsAndGroupRank(t *testing.T) {
	e, err := New(nil, []store.GroupPriority{
		{Group: "SubsPlease", Rank: 1}, {Group: "Erai-raws", Rank: 2},
		{Group: "Judas", Rank: 1, SeriesID: 5}, {Group: "erai-raws", Rank: 2, SeriesID: 5},
	}, DefaultRanking(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Groups(5); !slices.Equal(got, []string{"Judas", "erai-raws", "SubsPlease"}) {
		t.Errorf("Groups(5) = %v", got)
	}
	if got := e.Groups(6); !slices.Equal(got, []string{"SubsPlease", "Erai-raws"}) {
		t.Errorf("Groups(6) = %v", got)
	}
	if r, ok := e.GroupRank(5, "judas"); r != 1 || !ok {
		t.Errorf("GroupRank(5, judas) = %d, %v", r, ok)
	}
	if r, ok := e.GroupRank(6, "Erai-raws"); r != 2 || !ok {
		t.Errorf("GroupRank(6, Erai-raws) = %d, %v", r, ok)
	}
	if _, ok := e.GroupRank(6, "Other"); ok {
		t.Error("unlisted group reported as listed")
	}
}

// A candidate whose source reports no seeder counts matches no seeders condition.
func TestSeedersUnknownMatchesNothing(t *testing.T) {
	f := fields["release.seeders"]
	for _, unknown := range []bool{false, true} {
		c := &Candidate{Release: source.Release{Seeders: 0}, SeedersUnknown: unknown}
		low := f.get(c).n < 1
		if low == unknown {
			t.Errorf("unknown=%v: seeders < 1 is %v", unknown, low)
		}
	}
}

func TestGroupLockRejectsOtherGroups(t *testing.T) {
	e := defaultEngine(t).WithGroupLocks(map[int64]store.GroupLock{
		1: {SeriesID: 1, Group: "Erai-raws", Origin: store.LockOriginManual}})
	cands := []Candidate{cand("sp", "SubsPlease", 1080), cand("erai", " erai-raws ", 1080)}
	res := e.Evaluate(cands)
	if res[0].Accepted || !hasReason(res[0], "locked to Erai-raws") || !res[1].Accepted {
		t.Fatalf("results %+v", res)
	}
	e = e.WithGroupLocks(map[int64]store.GroupLock{1: {SeriesID: 1, Origin: store.LockOriginUnlocked}})
	if res := e.Evaluate(cands[:1]); !res[0].Accepted {
		t.Errorf("unlocked row rejected: %+v", res[0])
	}
}

// Every numeric operator is false for an unknown value; a known 0 compares normally.
func TestNumericOperatorsUnknown(t *testing.T) {
	ops := []struct {
		op      Op
		val     string
		unknown bool
		known   bool
	}{
		{OpNe, "0", false, false}, {OpEq, "0", false, true}, {OpGt, "0", false, false},
		{OpLt, "5", false, true}, {OpGe, "0", false, true}, {OpLe, "0", false, true},
	}
	for _, o := range ops {
		cond, err := compileCondition(store.RuleCondition{Field: "release.seeders", Op: string(o.op), Value: o.val})
		if err != nil {
			t.Fatal(err)
		}
		if got := cond.eval(&Candidate{SeedersUnknown: true}); got != o.unknown {
			t.Errorf("unknown seeders %s %s = %v", o.op, o.val, got)
		}
		if got := cond.eval(&Candidate{}); got != o.known {
			t.Errorf("0 seeders %s %s = %v", o.op, o.val, got)
		}
	}
}
