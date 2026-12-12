// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func seeded() ([]store.Rule, Ranking) {
	return DefaultRules(), DefaultRanking(testPrefs.Resolution)
}

func largeLimit(t *testing.T, rs []store.Rule) string {
	t.Helper()
	for _, r := range rs {
		if r.Name == ruleTooLarge {
			if err := Validate(r); err != nil {
				t.Fatalf("%s does not compile: %v", r.Name, err)
			}
			return r.Conditions[0].Value
		}
	}
	t.Fatal("no size limit rule")
	return ""
}

func TestSeededSetupIsBestAvailable(t *testing.T) {
	rs, rk := seeded()
	if got := DetectPreset("", rs, rk, testPrefs); got != PresetBest {
		t.Fatalf("seeded setup = %q, want best", got)
	}
}

func TestApplyEachPreset(t *testing.T) {
	want := map[Preset]struct {
		res   []string
		limit string
	}{
		PresetBest:  {[]string{"1080p", "720p"}, "16GiB"},
		Preset1080:  {[]string{"1080p", "720p", "480p"}, "4GiB"},
		PresetSmall: {[]string{"720p", "480p", "1080p"}, "1GiB"},
	}
	for _, p := range Presets() {
		t.Run(string(p), func(t *testing.T) {
			rs, rk := seeded()
			// From any preset to p, in place.
			for i := range rs {
				rs[i].ID = int64(i + 1)
			}
			cur := PresetBest
			if p == PresetBest {
				cur = PresetSmall
				rs, rk = applyOnly(t, PresetSmall, rs, rk)
			}
			out, nrk, rebuilt := ApplyPreset(p, cur, rs, rk, testPrefs)
			if rebuilt {
				t.Fatal("a preset to preset switch must edit in place")
			}
			for i := range out {
				if out[i].ID != int64(i+1) {
					t.Errorf("rule %q lost its ID", out[i].Name)
				}
			}
			if !slices.Equal(nrk.Resolutions, want[p].res) {
				t.Errorf("resolutions = %v, want %v", nrk.Resolutions, want[p].res)
			}
			for _, res := range want[p].res { // the text says what is stored
				if !strings.Contains(p.Summary(), res) {
					t.Errorf("summary %q does not name %s", p.Summary(), res)
				}
			}
			if got := largeLimit(t, out); got != want[p].limit {
				t.Errorf("limit = %s, want %s", got, want[p].limit)
			}
			if !slices.Equal(nrk.Criteria, allCriteria) {
				t.Errorf("criteria changed: %v", nrk.Criteria)
			}
			if got := DetectPreset("", out, nrk, testPrefs); got != p {
				t.Errorf("detected %q after applying", got)
			}
			if _, err := New(out, nil, nrk); err != nil {
				t.Errorf("the engine does not accept the result: %v", err)
			}
		})
	}
}

// applyOnly applies p to the defaults and returns the result, for setting up a start state.
func applyOnly(t *testing.T, p Preset, rs []store.Rule, rk Ranking) ([]store.Rule, Ranking) {
	t.Helper()
	out, nrk, _ := ApplyPreset(p, PresetBest, rs, rk, testPrefs)
	return out, nrk
}

func TestChosenPresetBreaksTies(t *testing.T) {
	prefs := testPrefs
	prefs.Resolution = []string{"720p", "480p", "1080p"} // best looks like small, apart from the limit
	rs, rk := DefaultRules(), DefaultRanking(prefs.Resolution)
	if got := DetectPreset("", rs, rk, prefs); got != PresetBest {
		t.Fatalf("got %q", got)
	}
	if got := DetectPreset(PresetSmall, rs, rk, prefs); got != PresetBest {
		t.Errorf("a stale choice must not win over what is stored: %q", got)
	}
}

func TestCustomSetupsAreKeptAndDetected(t *testing.T) {
	mutate := map[string]func(rs []store.Rule, rk *Ranking) []store.Rule{
		"extra rule": func(rs []store.Rule, _ *Ranking) []store.Rule {
			return append(rs, store.Rule{Name: "no cam", Enabled: true, Action: "discard", Match: "all",
				Conditions: []store.RuleCondition{{Field: "release.title", Op: "contains", Value: "cam"}}})
		},
		"rule disabled": func(rs []store.Rule, _ *Ranking) []store.Rule { rs[0].Enabled = false; return rs },
		"rule removed":  func(rs []store.Rule, _ *Ranking) []store.Rule { return rs[1:] },
		"rule edited": func(rs []store.Rule, _ *Ranking) []store.Rule {
			rs[1].Conditions = []store.RuleCondition{{Field: "release.title", Op: "contains", Value: "x"}}
			return rs
		},
		"criteria reordered": func(rs []store.Rule, rk *Ranking) []store.Rule {
			rk.Criteria = slices.Clone(rk.Criteria)
			slices.Reverse(rk.Criteria)
			return rs
		},
		"other resolutions": func(rs []store.Rule, rk *Ranking) []store.Rule { rk.Resolutions = []string{"2160p"}; return rs },
		"codec preference": func(rs []store.Rule, rk *Ranking) []store.Rule {
			rk.Media.Global.Codecs = []string{"hevc"}
			return rs
		},
		"series override": func(rs []store.Rule, rk *Ranking) []store.Rule {
			rk.Media.Series = map[int64]MediaPrefs{7: {Dub: PolicyPrefer}}
			return rs
		},
		"scoped rule": func(rs []store.Rule, _ *Ranking) []store.Rule { rs[0].Scope = []int64{3}; return rs },
	}
	for name, f := range mutate {
		t.Run(name, func(t *testing.T) {
			rs, rk := seeded()
			rs = f(rs, &rk)
			if got := DetectPreset(PresetBest, rs, rk, testPrefs); got != PresetCustom {
				t.Fatalf("detected %q, want custom", got)
			}
		})
	}
	t.Run("seeder floor and language are not custom", func(t *testing.T) {
		rs, rk := seeded()
		for i := range rs {
			if rs[i].Name == ruleMinSeeders {
				rs[i].Conditions = []store.RuleCondition{{Field: "release.seeders", Op: "lt", Value: "5"}}
			}
		}
		rk.Media.Global.Dub = PolicyPrefer
		if got := DetectPreset("", rs, rk, testPrefs); got != PresetBest {
			t.Errorf("detected %q", got)
		}
	})
}

func TestApplyFromCustomRebuilds(t *testing.T) {
	rs, rk := seeded()
	rs = append(rs, store.Rule{ID: 99, Name: "mine", Enabled: true, Action: "discard", Match: "all",
		Conditions: []store.RuleCondition{{Field: "release.title", Op: "contains", Value: "x"}}})
	rk.Criteria = slices.Clone(rk.Criteria)
	slices.Reverse(rk.Criteria)
	rk.Media.Global = MediaPrefs{Dub: PolicyPrefer, Hardsub: PolicyReject, Codecs: []string{"hevc"}}
	rk.Media.Series = map[int64]MediaPrefs{7: {Dub: PolicyReject}}

	out, nrk, rebuilt := ApplyPreset(PresetSmall, PresetCustom, rs, rk, testPrefs)
	if !rebuilt {
		t.Fatal("leaving custom must rebuild")
	}
	for _, r := range out {
		if r.ID != 0 || r.Name == "mine" {
			t.Errorf("rebuilt rules must be the preset's own: %+v", r)
		}
	}
	if got := DetectPreset("", out, nrk, testPrefs); got != PresetSmall {
		t.Errorf("detected %q", got)
	}
	g := nrk.Media.Global
	if g.Dub != PolicyPrefer || g.Hardsub != PolicyReject {
		t.Errorf("the language policies must survive: %+v", g)
	}
	if len(g.Codecs) != 0 || len(nrk.Media.Series) != 0 {
		t.Errorf("format preferences and overrides must be reset: %+v", nrk.Media)
	}
}

func TestLanguage(t *testing.T) {
	_, rk := seeded()
	if got := DetectLanguage(rk.Media); got != LangSubs {
		t.Fatalf("default = %q", got)
	}
	if got := DetectLanguage(nil); got != LangSubs {
		t.Fatalf("no preferences = %q", got)
	}
	for _, l := range Languages() {
		nrk := ApplyLanguage(rk, l)
		if got := DetectLanguage(nrk.Media); got != l {
			t.Errorf("%s: detected %q", l, got)
		}
		if err := nrk.Validate(); err != nil {
			t.Errorf("%s: %v", l, err)
		}
		// The language never touches the preset or the other format preferences.
		rs, _ := seeded()
		if got := DetectPreset("", rs, nrk, testPrefs); got != PresetBest {
			t.Errorf("%s: preset became %q", l, got)
		}
	}
	rk.Media.Global.Sub = PolicyReject
	if got := DetectLanguage(rk.Media); got != LangCustom {
		t.Errorf("reject sub = %q, want custom", got)
	}
	rk.Media.Global.Hardsub = PolicyAvoid // not part of the choice
	if got := DetectLanguage(ApplyLanguage(rk, LangDub).Media); got != LangDub {
		t.Errorf("hardsub changes the choice: %q", got)
	}
}
