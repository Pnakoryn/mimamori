// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func seedQuality(t *testing.T, e *env) {
	t.Helper()
	if _, err := rules.Seed(t.Context(), e.st, e.cfg.Preferences); err != nil {
		t.Fatal(err)
	}
}

// qualityNow reads the stored setup the way the page does.
func qualityNow(t *testing.T, e *env) (rs []store.Rule, rk rules.Ranking, cur rules.Preset) {
	t.Helper()
	rs, rk, cur, err := e.srv.qualityState(t.Context(), e.st)
	if err != nil {
		t.Fatal(err)
	}
	return rs, rk, cur
}

func limitOf(rs []store.Rule) string {
	for _, r := range rs {
		if r.Name == "episode too large" {
			return r.Conditions[0].Value
		}
	}
	return ""
}

func TestQualityPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	body := e.page("GET", "/settings/quality", nil, 200).Body.String()
	for _, w := range []string{"Quality", "Best available", "1080p preferred", "Smaller files",
		`name="language"`, "Preferred release groups", `value="best" checked`} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	// The custom editors are linked from a collapsed block.
	custom := strings.Index(body, `<summary class="muted small">Custom setup</summary>`)
	if custom < 0 || !hasLink(body[custom:], "/rules") || !hasLink(body[custom:], "/groups") {
		t.Error("no collapsed links to the custom editors")
	}
	if strings.Contains(body, "Replace my custom") {
		t.Error("a seeded setup is not custom")
	}
	e.page("GET", "/rules", nil, 200)
	e.page("GET", "/groups", nil, 200)
}

func TestQualitySwitchPresets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	rs0, _, _ := qualityNow(t, e)
	ids := func(rs []store.Rule) []int64 {
		var out []int64
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	for _, c := range []struct {
		preset, limit string
		res           []string
	}{
		{"small", "1GiB", []string{"720p", "480p", "1080p"}},
		{"1080p", "4GiB", []string{"1080p", "720p", "480p"}},
		{"best", "16GiB", []string{"1080p", "720p"}},
	} {
		loc := e.post("/settings/quality/preset", url.Values{"preset": {c.preset}})
		if !strings.HasPrefix(loc, "/settings/quality?") || strings.Contains(loc, "err=") {
			t.Fatalf("%s: redirect %q", c.preset, loc)
		}
		rs, rk, cur := qualityNow(t, e)
		if string(cur) != c.preset || limitOf(rs) != c.limit || !slices.Equal(rk.Resolutions, c.res) {
			t.Errorf("%s: preset %q, limit %s, resolutions %v", c.preset, cur, limitOf(rs), rk.Resolutions)
		}
		if !slices.Equal(ids(rs), ids(rs0)) {
			t.Errorf("%s: switching between presets must edit the rules in place", c.preset)
		}
		if body := e.page("GET", "/settings/quality", nil, 200).Body.String(); !strings.Contains(body, `value="`+c.preset+`" checked`) {
			t.Errorf("%s: page does not show it as in use", c.preset)
		}
	}
	e.page("POST", "/settings/quality/preset", url.Values{"preset": {"custom"}}, 400)
	e.page("POST", "/settings/quality/preset", url.Values{"preset": {"nope"}}, 400)
}

func TestQualityCustomSetupIsKept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	ctx := t.Context()
	if _, err := e.st.CreateRule(ctx, store.Rule{Name: "no cam", Enabled: true, Priority: 50, Action: "discard", Match: "all",
		Conditions: []store.RuleCondition{{Field: "release.title", Op: "contains", Value: "cam"}}}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/settings/quality", nil, 200).Body.String()
	if !strings.Contains(body, `value="custom" checked disabled`) {
		t.Error("the custom setup is not shown as Custom")
	}
	if !strings.Contains(body, "Replace my custom rules") {
		t.Error("no confirmation offered")
	}
	before, _, _ := qualityNow(t, e)

	// Without the confirmation nothing changes.
	loc := e.post("/settings/quality/preset", url.Values{"preset": {"small"}})
	if !strings.Contains(loc, "err=") {
		t.Errorf("redirect %q, want an error", loc)
	}
	after, _, cur := qualityNow(t, e)
	if cur != rules.PresetCustom || len(after) != len(before) {
		t.Fatalf("a refused switch changed the setup: %q, %d rules", cur, len(after))
	}
	// Language and group changes keep a custom setup custom.
	e.post("/settings/quality/language", url.Values{"language": {"dub"}})
	e.post("/groups/add", url.Values{"name": {"ASW"}, "back": {"/settings/quality"}})
	if _, _, cur := qualityNow(t, e); cur != rules.PresetCustom {
		t.Errorf("after language and groups: %q", cur)
	}
	// With it the preset replaces the custom rules, and the language choice stays.
	loc = e.post("/settings/quality/preset", url.Values{"preset": {"small"}, "confirm": {"1"}})
	if strings.Contains(loc, "err=") {
		t.Fatalf("redirect %q", loc)
	}
	rs, rk, cur := qualityNow(t, e)
	if cur != rules.PresetSmall || len(rs) != len(before)-1 || limitOf(rs) != "1GiB" {
		t.Errorf("after confirming: %q, %d rules, limit %s", cur, len(rs), limitOf(rs))
	}
	if rules.DetectLanguage(rk.Media) != rules.LangDub {
		t.Error("the language choice was lost")
	}
}

func TestQualityEditedInTheEditorsShowsAsCustom(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	e.post("/settings/quality/preset", url.Values{"preset": {"1080p"}})
	rs, _, _ := qualityNow(t, e)
	e.post("/rules/"+itoa(rs[0].ID)+"/enable", url.Values{"enabled": {"0"}})
	if _, _, cur := qualityNow(t, e); cur != rules.PresetCustom {
		t.Errorf("after disabling a rule: %q", cur)
	}
}

func TestQualityLanguage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	for _, c := range []struct {
		l              string
		sub, dual, dub rules.Policy
	}{
		{"dual", "allow", "prefer", "avoid"},
		{"dub", "avoid", "allow", "prefer"},
		{"subs", "prefer", "allow", "avoid"},
	} {
		e.post("/settings/quality/language", url.Values{"language": {c.l}})
		_, rk, cur := qualityNow(t, e)
		g := rk.Media.Global
		if g.Sub != c.sub || g.Dual != c.dual || g.Dub != c.dub {
			t.Errorf("%s: policies %+v", c.l, g)
		}
		if cur != rules.PresetBest {
			t.Errorf("%s: the preset changed to %q", c.l, cur)
		}
		if body := e.page("GET", "/settings/quality", nil, 200).Body.String(); !strings.Contains(body, `name="language" value="`+c.l+`" checked`) {
			t.Errorf("%s: not shown as chosen", c.l)
		}
	}
	e.page("POST", "/settings/quality/language", url.Values{"language": {"other"}}, 400)
}

// customLanguage is a complete Custom language form.
func customLanguage() url.Values {
	return url.Values{"language": {"custom"}, "sub": {"prefer"}, "dual": {"avoid"}, "dub": {"reject"},
		"hardsub": {"avoid"}, "cinema": {"reject"}, "codecs": {"HEVC, avc"}, "bit_depths": {"10"}, "sources": {""}}
}

// TestQualityCustomLanguage: the per-kind selects live in the Custom choice of "Language and
// audio", show what is stored and save with the same form as the presets.
func TestQualityCustomLanguage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PUT", "/api/media", `{"prefs":{"sub":"allow","dual":"allow","dub":"prefer","hardsub":"reject","cinema":"reject","codecs":["av1"],"bit_depths":[10,8],"sources":["bd"]}}`, 200, nil)
	body := e.page("GET", "/settings/quality", nil, 200).Body.String()
	lang, _, _ := strings.Cut(panelHTML(t, body, "language"), "</section>")
	for _, want := range []string{`name="language" value="custom" checked`, "You chose the languages and formats yourself.",
		`<select name="sub">`, `<select name="dub">`, `<option value="prefer" selected>`, `<option value="reject" selected>`,
		`value="av1"`, `value="10, 8"`, `value="bd"`} {
		if !strings.Contains(lang, want) {
			t.Errorf("language panel lacks %q", want)
		}
	}
	main, _, _ := strings.Cut(body, "</main>")
	if strings.Contains(main, "Diagnostics") {
		t.Error("the Quality page still names Diagnostics")
	}

	// Changed selects are stored.
	if loc := e.post("/settings/quality/language", customLanguage()); !strings.HasSuffix(loc, "#language") {
		t.Errorf("custom save redirects to %q", loc)
	}
	mc, err := e.srv.mediaConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	g := mc.Global
	if g.Sub != rules.PolicyPrefer || g.Dual != rules.PolicyAvoid || g.Dub != rules.PolicyReject || g.Hardsub != rules.PolicyAvoid ||
		len(g.Codecs) != 2 || g.Codecs[0] != "hevc" || len(g.BitDepths) != 1 || g.BitDepths[0] != 10 || len(g.Sources) != 0 {
		t.Fatalf("custom = %+v", g)
	}

	// A preset replaces the language policies and keeps the rest.
	e.post("/settings/quality/language", url.Values{"language": {"dual"}, "sub": {"reject"}})
	mc, _ = e.srv.mediaConfig(t.Context())
	if rules.DetectLanguage(&mc) != rules.LangDual || mc.Global.Hardsub != rules.PolicyAvoid || mc.Global.Codecs[0] != "hevc" {
		t.Errorf("after the preset: %+v", mc.Global)
	}
	if body := e.page("GET", "/settings/quality", nil, 200).Body.String(); !strings.Contains(body, `name="language" value="dual" checked`) {
		t.Error("the preset is not shown as chosen")
	}

	// A Custom form without policies is refused and stores nothing.
	before, _ := e.srv.mediaConfig(t.Context())
	body = e.page("POST", "/settings/quality/language", url.Values{"language": {"custom"}}, 200).Body.String()
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `name="language" value="custom" checked`) {
		t.Error("the refused custom form is not shown with its error")
	}
	if after, _ := e.srv.mediaConfig(t.Context()); after.Global.Dual != before.Global.Dual {
		t.Errorf("stored despite the error: %+v", after.Global)
	}
}

func TestQualityGroupList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	post := func(path string, kv url.Values) string {
		kv.Set("back", "/settings/quality")
		return e.post(path, kv)
	}
	if loc := post("/groups/add", url.Values{"name": {"SubsPlease, Erai-raws\nASW"}}); !strings.HasPrefix(loc, "/settings/quality?") {
		t.Errorf("add redirects to %q", loc)
	}
	post("/groups/move", url.Values{"name": {"ASW"}, "dir": {"up"}})
	post("/groups/order", url.Values{"group": {"Erai-raws", "ASW", "SubsPlease"}})
	if loc := post("/groups/remove", url.Values{"name": {"ASW"}}); !strings.HasPrefix(loc, "/settings/quality?") {
		t.Errorf("remove redirects to %q", loc)
	}
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
	gs, _ := e.srv.groupsOf(r, 0)
	if !slices.Equal(gs, []string{"Erai-raws", "SubsPlease"}) {
		t.Errorf("groups = %v", gs)
	}
	body := e.page("GET", "/settings/quality", nil, 200).Body.String()
	if strings.Contains(body, "Erai-raws") || strings.Contains(body, "/groups/add") || !hasLink(body, "/groups") {
		t.Error("the quality page holds the global group list instead of linking to it")
	}
	body = e.page("GET", "/groups", nil, 200).Body.String()
	if !strings.Contains(body, "Erai-raws") || !strings.Contains(body, "SubsPlease") {
		t.Error("the groups page does not list the groups")
	}
	// A back address that leaves the server is ignored.
	if loc := e.post("/groups/add", url.Values{"name": {"X"}, "back": {"https://evil.example/"}}); !strings.HasPrefix(loc, "/groups?") {
		t.Errorf("hostile back address: %q", loc)
	}
}

// A preset whose resolutions lack the upgrade cutoff's is refused with the message and
// stores nothing; with no cutoff it applies.
func TestQualityPresetRefusedWhenItDropsTheCutoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedQuality(t, e)
	e.post("/settings/quality/preset", url.Values{"preset": {"small"}})
	e.post("/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"480p"}, "cutoff_group_rank": {"2"}})
	rs0, rk0, cur0 := qualityNow(t, e)
	loc := e.post("/settings/quality/preset", url.Values{"preset": {"best"}})
	if !strings.Contains(loc, "err=") || !strings.Contains(loc, "cutoff") {
		t.Fatalf("redirect %q", loc)
	}
	rs, rk, cur := qualityNow(t, e)
	if cur != cur0 || !slices.Equal(rk.Resolutions, rk0.Resolutions) || limitOf(rs) != limitOf(rs0) {
		t.Errorf("a refused preset stored something: %q %v", cur, rk.Resolutions)
	}
	free := newEnv(t)
	seedQuality(t, free)
	if loc := free.post("/settings/quality/preset", url.Values{"preset": {"best"}}); strings.Contains(loc, "err=") {
		t.Errorf("no cutoff, but refused: %q", loc)
	}
}
