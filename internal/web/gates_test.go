// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func TestGatesAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var g api.GatesBody
	e.do("GET", "/api/gates", nil, 200, &g)
	if g.Preset != "all_missing" || len(g.Overrides) != 0 || len(g.Chain) != len(gates.DefaultOrder) {
		t.Fatalf("defaults %+v", g)
	}

	// Bocchi: 1-2 on disk, progress 1. A look-ahead of 2 counts episode 2 and lets 3 through.
	e.do("PUT", "/api/gates", `{"look_ahead":{"enabled":true,"max":2}}`, 200, &g)
	if !g.Gates.LookAhead.Enabled || g.Gates.LookAhead.Max != 2 || g.Chain[len(g.Chain)-1] != gates.LookAhead {
		t.Errorf("after put %+v", g)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.WantedRanges != "3" || len(d.Held) != 1 || d.Held[0].Gate != gates.LookAhead || d.Held[0].Ranges != "4-12" {
		t.Errorf("series with look-ahead: wanted %q held %+v", d.WantedRanges, d.Held)
	}
	if ep := d.Grid[4]; ep.State != epSkipped || ep.Gate != "look_ahead" || !strings.Contains(ep.Reason, "look-ahead") {
		t.Errorf("grid episode 5 %+v", ep)
	}

	// A merge patch: null goes back to the config file's value, the rest stays.
	g = api.GatesBody{}
	e.do("PUT", "/api/gates", `{"look_ahead":{"enabled":null},"air_date":{"days":7}}`, 200, &g)
	want := gates.Patch{"look_ahead": map[string]any{"max": float64(2)}, "air_date": map[string]any{"days": float64(7)}}
	if g.Gates.LookAhead.Enabled || !reflect.DeepEqual(g.Overrides, want) {
		t.Errorf("merged %+v", g.Overrides)
	}
	for _, bad := range []string{`{"look_ahead":{"max":"x"}}`, `{"bogus":{}}`, `[1]`, `{"air_date":{"days":-1}}`} {
		e.errorOf("PUT", "/api/gates", bad, 400)
	}
	g = api.GatesBody{}
	e.do("GET", "/api/gates", nil, 200, &g)
	if !reflect.DeepEqual(g.Overrides, want) {
		t.Errorf("a rejected put changed the overrides: %+v", g.Overrides)
	}
	g = api.GatesBody{}
	e.do("DELETE", "/api/gates", nil, 200, &g)
	if len(g.Overrides) != 0 {
		t.Errorf("after delete %+v", g.Overrides)
	}

	// wanted_policy is the preset shortcut of the global list-progress gate.
	e.do("PUT", "/api/settings", `{"wanted_policy":"after_progress"}`, 200, nil)
	e.do("GET", "/api/gates", nil, 200, &g)
	if g.Preset != "after_progress" || !g.Gates.ListProgress.Enabled {
		t.Errorf("after the preset %+v", g)
	}
	var s api.SettingsBody
	e.do("PUT", "/api/gates", `{"list_progress":{"offset":1}}`, 200, nil)
	e.do("GET", "/api/settings", nil, 200, &s)
	if s.WantedPolicy != "custom" {
		t.Errorf("wanted_policy %q with an offset", s.WantedPolicy)
	}
}

func TestSeriesGatesAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d api.SeriesDetail
	// No release was seen and AniList has no schedule for a finished show: air dates unknown.
	e.do("PATCH", "/api/series/130003", `{"gates":{"air_date":{"enabled":true}}}`, 200, &d)
	if d.WantedCount != 0 || len(d.Held) != 1 || d.Held[0].Ranges != "3-12" || !strings.Contains(d.Held[0].Reason, "air date unknown") {
		t.Errorf("air-date gate: wanted %d held %+v", d.WantedCount, d.Held)
	}
	if !d.Gates.AirDate.Enabled || len(d.GateOverrides) != 1 || d.Policy != "" {
		t.Errorf("gates %+v overrides %v policy %q", d.Gates.AirDate, d.GateOverrides, d.Policy)
	}
	// Frieren follows the global configuration.
	var f api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &f)
	if f.Gates.AirDate.Enabled || len(f.GateOverrides) != 0 || len(f.Held) != 0 {
		t.Errorf("frieren %+v", f.Held)
	}

	// policy and gates combine; the policy is the series' own list-progress setting.
	d = api.SeriesDetail{}
	e.do("PATCH", "/api/series/130003", `{"policy":"after_progress","gates":{"air_date":null}}`, 200, &d)
	if d.Policy != "after_progress" || d.EffectivePolicy != "after_progress" || d.Gates.AirDate.Enabled {
		t.Errorf("combined %+v %v", d.SeriesView, d.GateOverrides)
	}
	var list []api.SeriesView
	e.do("GET", "/api/series", nil, 200, &list)
	if list[0].Policy != "after_progress" || list[1].Policy != "" {
		t.Errorf("list policies %q %q", list[0].Policy, list[1].Policy)
	}

	for _, bad := range []string{`{"gates":{"run_caps":{"per_run":1}}}`, `{"gates":{"look_ahead":{"max":0,"enabled":true}}}`,
		`{"gates":[1]}`, `{"gates":{"nope":{}}}`} {
		e.errorOf("PATCH", "/api/series/130003", bad, 400)
	}
	d = api.SeriesDetail{}
	e.do("PATCH", "/api/series/130003", `{"gates":null}`, 200, &d)
	if len(d.GateOverrides) != 0 || d.Policy != "" {
		t.Errorf("cleared %v %q", d.GateOverrides, d.Policy)
	}
	if m, _ := e.st.ListSeriesGates(context.Background()); len(m) != 0 {
		t.Errorf("stored %v", m)
	}
}

func gatesForm(c gates.Config) url.Values {
	v := url.Values{}
	b := func(name string, on bool) {
		if on {
			v.Set(name, "1")
		}
	}
	b("list_status.enabled", c.ListStatus.Enabled)
	v["list_status.statuses"] = c.ListStatus.Statuses
	b("list_status.planning_only_airing", c.ListStatus.PlanningOnlyAiring)
	b("format.enabled", c.Format.Enabled)
	b("format.specials", c.Format.Specials)
	b("format.ova", c.Format.OVA)
	b("format.movies", c.Format.Movies)
	b("list_progress.enabled", c.ListProgress.Enabled)
	b("air_date.enabled", c.AirDate.Enabled)
	b("look_ahead.enabled", c.LookAhead.Enabled)
	b("run_caps.enabled", c.RunCaps.Enabled)
	for k, n := range map[string]int{"list_progress.offset": c.ListProgress.Offset, "air_date.days": c.AirDate.Days,
		"look_ahead.max": c.LookAhead.Max, "run_caps.per_run": c.RunCaps.PerRun, "run_caps.per_day": c.RunCaps.PerDay} {
		v.Set(k, strconv.Itoa(n))
	}
	return v
}

func TestGatesPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	for _, w := range []string{"<h1>Gates</h1>", `name="look_ahead.max" value="3"`, "Already downloaded"} {
		if !strings.Contains(body, w) {
			t.Errorf("gates page lacks %q", w)
		}
	}
	// Saving the unchanged form stores nothing.
	e.post("/settings/gates", gatesForm(e.cfg.Gates))
	if p, _ := wanted.GlobalPatch(ctx, e.st); p != nil {
		t.Errorf("unchanged form stored %v", p)
	}
	c := e.cfg.Gates
	c.LookAhead.Enabled, c.LookAhead.Max = true, 4
	c.RunCaps.Enabled, c.RunCaps.PerDay = true, 10
	loc := e.post("/settings/gates", gatesForm(c))
	if !strings.Contains(loc, "msg=Download+gates+saved") {
		t.Errorf("redirect %q", loc)
	}
	p, _ := wanted.GlobalPatch(ctx, e.st)
	want := gates.Patch{"look_ahead": map[string]any{"enabled": true, "max": float64(4)},
		"run_caps": map[string]any{"enabled": true, "per_day": float64(10)}}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("stored %v", p)
	}
	if body := e.page("GET", "/settings/gates", nil, 200).Body.String(); !strings.Contains(body, "Reset the download gates") ||
		!strings.Contains(body, "per run no limit, per 24 h 10") {
		t.Error("saved values are not shown")
	}
	// A bad form saves nothing and says why.
	bad := gatesForm(c)
	bad.Set("look_ahead.max", "0")
	rec := e.page("POST", "/settings/gates", bad, 200)
	if b := rec.Body.String(); !strings.Contains(b, "Not saved") || !strings.Contains(b, "look_ahead.max") {
		t.Errorf("no explanation:\n%s", b)
	}
	if p2, _ := wanted.GlobalPatch(ctx, e.st); !reflect.DeepEqual(p2, want) {
		t.Errorf("a rejected form changed the overrides: %v", p2)
	}
	// Reset.
	e.post("/settings/gates/reset", url.Values{})
	if p, _ := wanted.GlobalPatch(ctx, e.st); p != nil {
		t.Errorf("after reset %v", p)
	}
}

// The gates page names each gate once, in the owner's words.
func TestGatesPageWords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	for _, n := range append(slices.Clone(gates.DefaultOrder), gates.RunCaps) {
		if c := strings.Count(body, ">"+gates.Title(n)+"<"); c != 1 {
			t.Errorf("%s: title %q occurs %d times", n, gates.Title(n), c)
		}
	}
	for _, w := range []string{"CURRENT", "PLANNING", "REPEATING", "ledger", "Run caps", "config file", "<code>gates</code> settings"} {
		if strings.Contains(body, w) {
			t.Errorf("the page says %q", w)
		}
	}
	if !strings.Contains(body, "Watching") {
		t.Error("the page does not name the Watching status")
	}
	if loc := e.post("/settings/gates/reset", url.Values{}); strings.Contains(loc, "config+file") || !strings.Contains(loc, "defaults") {
		t.Errorf("reset message %q", loc)
	}
}

func TestSeriesGatesForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if body := e.page("GET", "/series/130003?tab=details", nil, 200).Body.String(); !strings.Contains(body, `id="gates"`) {
		t.Fatal("no gates section on the series page")
	}
	loc := e.post("/series/130003/gates", url.Values{"look_ahead.enabled": {"on"}, "look_ahead.max": {"1"},
		"format.enabled": {""}, "list_status.statuses": {"current, paused"}})
	if !strings.Contains(loc, "msg=") {
		t.Errorf("redirect %q", loc)
	}
	m, _ := e.st.ListSeriesGates(ctx)
	p, _ := gates.ParsePatch(m[130003])
	want := gates.Patch{"look_ahead": map[string]any{"enabled": true, "max": float64(1)},
		"list_status": map[string]any{"statuses": []any{"CURRENT", "PAUSED"}}}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("stored %v", p)
	}
	body := e.page("GET", "/series/130003", nil, 200).Body.String() + e.page("GET", "/series/130003?tab=details", nil, 200).Body.String()
	for _, w := range []string{"Held back by the download gates", `<option value="on" selected>on</option>`,
		`name="look_ahead.max" value="1"`, `value="CURRENT, PAUSED"`} {
		if !strings.Contains(body, w) {
			t.Errorf("series page lacks %q", w)
		}
	}
	loc = e.post("/series/130003/gates", url.Values{"look_ahead.max": {"lots"}})
	if !strings.Contains(loc, "err=Not+saved") {
		t.Errorf("bad form redirect %q", loc)
	}
	loc = e.post("/series/130003/gates", url.Values{"look_ahead.enabled": {"on"}, "look_ahead.max": {"0"}})
	if !strings.Contains(loc, "err=Not+saved") {
		t.Errorf("invalid form redirect %q", loc)
	}
	e.post("/series/130003/gates", url.Values{"action": {"clear"}})
	if m, _ := e.st.ListSeriesGates(ctx); len(m) != 0 {
		t.Errorf("after clear %v", m)
	}
}
