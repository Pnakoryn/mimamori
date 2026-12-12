// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// globalPreset is the preset the stored global gates correspond to.
func globalPreset(t *testing.T, e *env) string {
	t.Helper()
	cfg, err := wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if err != nil {
		t.Fatal(err)
	}
	return gates.DownloadPresetOf(cfg)
}

// wantedNow counts the episodes the calculator wants with the gates in force.
func wantedNow(t *testing.T, e *env) libraryCount {
	t.Helper()
	res, err := e.srv.calculator(t.Context()).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := libraryCount{Known: len(res)}
	for _, r := range res {
		if len(r.Wanted) > 0 {
			out.Episodes += len(r.Wanted)
			out.Series++
		}
	}
	return out
}

func TestDownloadsPageShowsThePresets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	body := e.page("GET", "/settings/downloads", nil, 200).Body.String()
	for _, w := range []string{"Everything missing", "Only new episodes", "Keep pace with what I watch", `name="per_day"`,
		"Would look for", `id="mode"`, `action="/settings/downloads"`} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	for _, gone := range []string{"after_progress", "former wanted", `value="custom"`} {
		if strings.Contains(body, gone) {
			t.Errorf("page shows %q", gone)
		}
	}
	if hasLink(body, "/settings/gates") {
		t.Error("link to the chain editor without a custom chain")
	}
	if !strings.Contains(body, `href="/settings/downloads" aria-current="page"`) {
		t.Error("the tab is not current")
	}
}

func TestDownloadPresetsRoundTripThroughThePage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	for _, name := range []string{gates.DownloadKeepPace, gates.DownloadNewOnly, gates.DownloadAllMissing, gates.DownloadNewOnly} {
		e.post("/settings/downloads", url.Values{"preset": {name}})
		if got := globalPreset(t, e); got != name {
			t.Fatalf("posted %s, stored gates are %s", name, got)
		}
		body := e.page("GET", "/settings/downloads", nil, 200).Body.String()
		if !strings.Contains(body, `value="`+name+`" checked`) {
			t.Errorf("%s is not the checked choice", name)
		}
		// One checked preset, and the mode choice has its own one checked radio.
		if n := strings.Count(body, `type="radio" name="preset"`); n != 3 || strings.Count(body, " checked>") != 2 {
			t.Errorf("%s: %d choices, %d checked", name, n, strings.Count(body, " checked>"))
		}
	}
	// Back at the config file's values, nothing is stored.
	e.post("/settings/downloads", url.Values{"preset": {gates.DownloadAllMissing}})
	if p, _ := wanted.GlobalPatch(t.Context(), e.st); p != nil {
		t.Errorf("the default preset stores %v", p)
	}
	e.page("POST", "/settings/downloads", url.Values{"preset": {"after_progress"}}, 200)
	e.page("POST", "/settings/downloads", url.Values{"preset": {"bogus"}}, 200)
}

// The counts on the page are what the calculator wants once the preset is saved.
func TestDownloadPresetPreviewMatchesTheCalculator(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	for _, name := range gates.DownloadPresets {
		cfg, err := gates.ApplyDownloadPreset(e.cfg.Gates, name)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := e.srv.countFor(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		e.post("/settings/downloads", url.Values{"preset": {name}})
		if got := wantedNow(t, e); got != preview {
			t.Errorf("%s: preview %+v, calculator %+v", name, preview, got)
		}
		want := previewText(preview, 0)
		if body := e.page("GET", "/settings/downloads", nil, 200).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s: page lacks %q", name, want)
		}
	}
	// Looking at the page saves nothing.
	e.post("/settings/downloads", url.Values{"preset": {gates.DownloadAllMissing}})
	before := wantedNow(t, e)
	e.page("GET", "/settings/downloads", nil, 200)
	if after := wantedNow(t, e); after != before {
		t.Errorf("viewing the page changed the library: %+v to %+v", before, after)
	}
	if p, _ := wanted.GlobalPatch(t.Context(), e.st); p != nil {
		t.Errorf("viewing the page stored %v", p)
	}
}

func TestPreviewText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		n      libraryCount
		perDay int
		want   string
	}{
		{libraryCount{}, 0, "no series"},
		{libraryCount{Known: 3}, 0, "already here"},
		{libraryCount{Known: 12, Episodes: 107, Series: 11}, 0, "Would look for 107 episodes in 11 series."},
		{libraryCount{Known: 12, Episodes: 1, Series: 1}, 0, "Would look for 1 episode in 1 series."},
		{libraryCount{Known: 12, Episodes: 107, Series: 11}, 20, "At 20 a day that takes about 6 days."},
		{libraryCount{Known: 12, Episodes: 10, Series: 2}, 20, "Would look for 10 episodes in 2 series."},
	} {
		if got := previewText(c.n, c.perDay); !strings.Contains(got, c.want) {
			t.Errorf("%+v per day %d: %q lacks %q", c.n, c.perDay, got, c.want)
		}
	}
}

func TestExistingCustomChainIsKeptAndShownAsCustom(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	e.do("PUT", "/api/gates", `{"list_progress":{"enabled":true,"offset":1},"format":{"enabled":true}}`, 200, nil)
	body := e.page("GET", "/settings/downloads", nil, 200).Body.String()
	if !strings.Contains(body, `value="custom" checked`) || !strings.Contains(body, "after your list progress, keeping the last 1 watched") {
		t.Errorf("the custom chain is not shown as Custom:\n%s", body)
	}
	if !hasLink(body, "/settings/gates") {
		t.Error("Custom does not link the chain editor")
	}

	// Saving the form as it is (Custom checked) with a cap leaves the chain alone.
	e.post("/settings/downloads", url.Values{"preset": {"custom"}, "per_day": {"15"}})
	cfg, _ := wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if cfg.ListProgress.Offset != 1 || !cfg.Format.Enabled || !cfg.RunCaps.Enabled || cfg.RunCaps.PerDay != 15 {
		t.Errorf("after saving Custom with a cap: %+v", cfg)
	}

	// Choosing a preset replaces the three gates and leaves the others.
	e.post("/settings/downloads", url.Values{"preset": {gates.DownloadNewOnly}})
	cfg, _ = wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if gates.DownloadPresetOf(cfg) != gates.DownloadNewOnly || cfg.ListProgress.Offset != 0 || !cfg.Format.Enabled {
		t.Errorf("after choosing a preset: %+v", cfg)
	}
	body = e.page("GET", "/settings/downloads", nil, 200).Body.String()
	if strings.Contains(body, `value="custom"`) || !strings.Contains(body, "Other download rules are set up as well") {
		t.Error("the page after leaving Custom")
	}
}

func TestDailyCapIsAlwaysThere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	body := e.page("GET", "/settings/downloads", nil, 200).Body.String()
	if !strings.Contains(body, `name="per_day" value="0"`) {
		t.Error("no cap field with no limit set")
	}
	e.post("/settings/downloads", url.Values{"per_day": {"12"}})
	cfg, _ := wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if !cfg.RunCaps.Enabled || cfg.RunCaps.PerDay != 12 || globalPreset(t, e) != gates.DownloadAllMissing {
		t.Errorf("cap 12: %+v", cfg.RunCaps)
	}
	if body := e.page("GET", "/settings/downloads", nil, 200).Body.String(); !strings.Contains(body, `name="per_day" value="12"`) {
		t.Error("the saved cap is not shown")
	}
	// A cap beside a preset; the per-run cap of the editor survives.
	e.do("PUT", "/api/gates", `{"run_caps":{"per_run":3}}`, 200, nil)
	e.post("/settings/downloads", url.Values{"preset": {gates.DownloadKeepPace}, "per_day": {"0"}})
	cfg, _ = wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if cfg.RunCaps.PerDay != 0 || cfg.RunCaps.PerRun != 3 || !cfg.RunCaps.Enabled || globalPreset(t, e) != gates.DownloadKeepPace {
		t.Errorf("no daily cap, per-run cap kept: %+v", cfg.RunCaps)
	}
	e.do("DELETE", "/api/gates", nil, 200, nil)
	e.post("/settings/downloads", url.Values{"per_day": {"5"}})
	e.post("/settings/downloads", url.Values{"per_day": {"0"}})
	if p, _ := wanted.GlobalPatch(t.Context(), e.st); p != nil {
		t.Errorf("no limit again stores %v", p)
	}
	for _, bad := range []string{"-1", "many", "1.5"} {
		e.page("POST", "/settings/downloads", url.Values{"per_day": {bad}}, 200)
	}
}

func TestGatesEditorLeadsBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	if !hasLink(body, "/settings/downloads") || !strings.Contains(body, "<h1>Gates</h1>") {
		t.Error("the editor does not lead back to What to download")
	}
}

func TestModeSwitchesReturnToWhereTheyStarted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/downloads", nil, 200).Body.String()
	if !strings.Contains(body, `name="mode" value="approve"`) || !strings.Contains(body, `name="back" value="/settings/downloads"`) {
		t.Errorf("the switch does not say where it started:\n%s", body)
	}
	loc := e.post("/settings/mode", url.Values{"mode": {"approve"}, "back": {"/settings/downloads"}})
	if !strings.HasPrefix(loc, "/settings/downloads?") {
		t.Errorf("redirect %q", loc)
	}
	// Anything else goes to Settings.
	loc = e.post("/settings/mode", url.Values{"mode": {"dry_run"}, "back": {"https://evil.example/"}})
	if !strings.HasPrefix(loc, "/settings?") {
		t.Errorf("redirect %q", loc)
	}
}

func TestSeriesDownloadChoice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	const bocchi = "/series/130003"
	choose := func(choice string) {
		t.Helper()
		e.post(bocchi+"/gates", url.Values{"choice": {choice}})
	}
	own := func() gates.Patch {
		t.Helper()
		_, p, err := e.srv.seriesGates(t.Context(), 130003)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	checked := func(want string) {
		t.Helper()
		body := e.page("GET", bocchi, nil, 200).Body.String()
		if !strings.Contains(body, `value="`+want+`" checked`) || strings.Count(body, `name="choice"`) != 4 {
			t.Errorf("%s is not the checked choice", want)
		}
	}
	checked("follow")

	choose("new_only")
	if gates.SeriesChoiceOf(own()) != gates.SeriesNewOnly {
		t.Errorf("stored %v", own())
	}
	checked("new_only")
	cfg, _, _ := e.srv.seriesGates(t.Context(), 130003)
	if gates.DownloadPresetOf(cfg) != gates.DownloadNewOnly {
		t.Errorf("effective gates %+v", cfg)
	}

	// Nothing: the series wants no episode.
	choose("nothing")
	checked("nothing")
	res, err := e.srv.calculator(t.Context()).Series(t.Context(), 130003)
	if err != nil || len(res.Wanted) != 0 {
		t.Errorf("nothing: wanted %v, %v", res.Wanted, err)
	}

	// Under a keep-pace global setting a series can still ask for everything missing.
	e.post("/settings/downloads", url.Values{"preset": {gates.DownloadKeepPace}})
	choose("all_missing")
	checked("all_missing")
	cfg, _, _ = e.srv.seriesGates(t.Context(), 130003)
	if gates.DownloadPresetOf(cfg) != gates.DownloadAllMissing {
		t.Errorf("series gates under keep_pace: %+v", cfg)
	}
	other, _, _ := e.srv.seriesGates(t.Context(), 154587)
	if gates.DownloadPresetOf(other) != gates.DownloadKeepPace {
		t.Errorf("another series: %+v", other)
	}

	// A per-gate override of diagnostics mode survives the simple choice.
	e.do("PATCH", "/api/series/130003", `{"gates":{"format":{"movies":false}}}`, 200, nil)
	choose("follow")
	p := own()
	if m, _ := p["format"].(map[string]any); m["movies"] != false || gates.SeriesChoiceOf(p) != gates.SeriesFollow {
		t.Errorf("after follow: %v", p)
	}
	checked("follow")

	// An override of the per-gate form that is none of the choices checks no radio.
	e.do("PATCH", "/api/series/130003", `{"gates":{"look_ahead":{"enabled":true}}}`, 200, nil)
	body := e.page("GET", bocchi, nil, 200).Body.String()
	if strings.Contains(body, `name="choice" value="follow" checked`) || !strings.Contains(body, "has its own settings from its download gates") {
		t.Error("a custom override is shown as a choice")
	}
	e.page("POST", bocchi+"/gates", url.Values{"choice": {"bogus"}}, 400)
	if gates.SeriesChoiceOf(own()) != gates.SeriesCustom {
		t.Errorf("a refused choice changed the overrides: %v", own())
	}
}

func TestSeriesPageTiers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, `<section class="panel" id="download">`) || !strings.Contains(body, "Download for this series") {
		t.Error("no download choice in sight")
	}
	if strings.Contains(body, `<section class="panel" id="gates">`) {
		t.Error("the per-gate section is on the overview")
	}
	if !strings.Contains(e.page("GET", "/series/130003?tab=details", nil, 200).Body.String(), `<section class="panel" id="gates">`) {
		t.Error("the per-gate section is not in the engine details")
	}
}

// TestGatesSaveKeepsDailyLimit: the gates page does not send the daily limit, so saving a
// page rendered before a newer limit was set on What to download keeps the newer limit.
func TestGatesSaveKeepsDailyLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	stale := gatesForm(e.cfg.Gates)
	stale.Del("run_caps.per_day")
	stale.Set("run_caps.per_run", "4")
	if strings.Contains(e.page("GET", "/settings/gates", nil, 200).Body.String(), `name="run_caps.per_day"`) {
		t.Error("the gates page still sends the daily limit")
	}
	e.post("/settings/downloads", url.Values{"preset": {"custom"}, "per_day": {"15"}})
	e.post("/settings/gates", stale)
	cfg, err := wanted.GlobalGates(t.Context(), e.st, e.cfg.Gates)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RunCaps.PerDay != 15 || cfg.RunCaps.PerRun != 4 {
		t.Errorf("after saving the gates page: per_day %d (want 15), per_run %d (want 4)", cfg.RunCaps.PerDay, cfg.RunCaps.PerRun)
	}
}

// What to download holds how long a pick waits, the grace period and the stall timeout.
func TestDownloadsTimingFields(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings/downloads", nil, 200).Body.String())
	for _, w := range []string{`id="dry-run"`, `name="expire" value="7d"`,
		`id="timing"`, `action="/settings/downloads/timing"`, `name="wanted_grace" value="`, `name="stall_timeout" value="6h"`} {
		if !strings.Contains(body, w) {
			t.Errorf("What to download lacks %q", w)
		}
	}
}

// One Save per panel: the Mode panel has one primary button, every panel has one, and the
// timing form carries how long a pick waits.
func TestDownloadsOnePrimaryPerPanel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings/downloads", nil, 200).Body.String())
	panels := strings.Split(body, `<section class="panel"`)[1:]
	if len(panels) == 0 {
		t.Fatal("no panels")
	}
	for _, p := range panels {
		p, _, _ = strings.Cut(p, "</section>")
		if n := strings.Count(p, `class="primary"`); n != 1 {
			t.Errorf("panel %.40q has %d primary buttons, want 1", p, n)
		}
	}
	if strings.Contains(body, `action="/settings/downloads/expire"`) || strings.Contains(body, "<legend>Mode</legend>") {
		t.Error("an expire form or a second Mode legend is there")
	}
}

// The Quality upgrades and fix-page submit buttons sit in div.actions like every other Save.
func TestSubmitButtonsAreInActions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	q := e.page("GET", "/settings/quality", nil, 200).Body.String()
	_, upgrades, ok := strings.Cut(q, `id="upgrades"`)
	if !ok {
		t.Fatal("no Quality upgrades panel")
	}
	if !strings.Contains(upgrades, `<div class="actions"><button class="primary" type="submit">Save</button></div>`) {
		t.Error("Quality upgrades Save is not inside div.actions")
	}
	fix := e.page("POST", "/series/130003/fix", url.Values{"problem": {"folder"}, "action": {"map"}, "custom": {"../outside"}}, 200).Body.String()
	if !strings.Contains(fix, `<div class="actions"><button class="primary" type="submit" name="action" value="map">Use this folder</button></div>`) {
		t.Error("fix page Use this folder is not inside div.actions")
	}
}

func TestDownloadsTimingFormSavesExpire(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	good := url.Values{"wanted_grace": {"24h"}, "stall_timeout": {"2h"}}
	bad := url.Values{"wanted_grace": {"24h"}, "stall_timeout": {"2h"}, "expire": {"soon"}}
	b := e.page("POST", "/settings/downloads/timing", bad, http.StatusOK).Body.String()
	wantFieldError(t, b, "expire")
	if stored := storedSettings(t, e.st); len(stored) != 0 {
		t.Errorf("a refused save stored %v", stored)
	}
	good.Set("expire", "48h")
	e.post("/settings/downloads/timing", good)
	eff, err := settings.Effective(t.Context(), e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Approval.Expire.Std() != 48*time.Hour {
		t.Errorf("approval.expire %v, want 48h", eff.Approval.Expire)
	}
}

func TestDownloadsExpireForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, bad := range []string{"0s", "-1h", "soon"} {
		b := e.page("POST", "/settings/downloads/expire", url.Values{"expire": {bad}}, http.StatusOK).Body.String()
		if !strings.Contains(b, "<h1>What to download</h1>") || !strings.Contains(b, `value="`+bad+`"`) {
			t.Errorf("expire=%s: not What to download with the typed value", bad)
		}
		wantFieldError(t, b, "expire")
	}
	if stored := storedSettings(t, e.st); len(stored) != 0 {
		t.Errorf("a refused expire stored %v", stored)
	}
	loc := e.post("/settings/downloads/expire", url.Values{"expire": {"48h"}})
	if !strings.HasPrefix(loc, "/settings/downloads?") || !strings.HasSuffix(loc, "#timing") {
		t.Errorf("redirect %q", loc)
	}
	eff, err := settings.Effective(t.Context(), e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Approval.Expire.Std() != 48*time.Hour {
		t.Errorf("approval.expire %v, want 48h", eff.Approval.Expire)
	}
}

func TestDownloadsTimingForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	before, err := wanted.Grace(ctx, e.st)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is stored unless both are valid.
	for _, v := range []url.Values{
		{"wanted_grace": {"-1h"}, "stall_timeout": {"2h"}},
		{"wanted_grace": {"24h"}, "stall_timeout": {"0s"}},
	} {
		b := e.page("POST", "/settings/downloads/timing", v, http.StatusOK).Body.String()
		if !strings.Contains(b, "<h1>What to download</h1>") {
			t.Errorf("%v: refusal is not What to download", v)
		}
		if v.Get("wanted_grace") == "-1h" {
			wantFieldError(t, b, "wanted_grace")
		} else {
			wantFieldError(t, b, "stall_timeout")
		}
	}
	if stored := storedSettings(t, e.st); len(stored) != 0 {
		t.Errorf("a refused save stored %v", stored)
	}
	if g, _ := wanted.Grace(ctx, e.st); g != before {
		t.Errorf("a refused save changed the grace period to %v", g)
	}
	loc := e.post("/settings/downloads/timing", url.Values{"wanted_grace": {"24h"}, "stall_timeout": {"2h"}, "expire": {"7d"}})
	if !strings.HasPrefix(loc, "/settings/downloads?") || !strings.HasSuffix(loc, "#timing") {
		t.Errorf("redirect %q", loc)
	}
	if g, _ := wanted.Grace(ctx, e.st); g != 24*time.Hour {
		t.Errorf("grace %v, want 24h", g)
	}
	eff, err := settings.Effective(ctx, e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Dispatch.StallTimeout.Std() != 2*time.Hour {
		t.Errorf("stall timeout %v, want 2h", eff.Dispatch.StallTimeout)
	}
}

// The new forms need the CSRF token and an admin.
func TestDownloadsTimingFormsNeedAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	a.open()
	tokens := scopeTokens(t, a)
	c, _ := a.login()
	for path, form := range map[string]url.Values{
		"/settings/downloads/expire": {"expire": {"48h"}},
		"/settings/downloads/timing": {"wanted_grace": {"24h"}, "stall_timeout": {"2h"}, "expire": {"48h"}},
	} {
		a.want(a.uiPost(path, form, cookie(c)), http.StatusForbidden)
		a.want(a.uiPost(path, form, tokens[store.ScopeAct]), http.StatusForbidden)
	}
	if stored := storedSettings(t, a.st); len(stored) != 0 {
		t.Errorf("a refused request stored %v", stored)
	}
}

// Durations show in the short human form, "7d" saves 168h, and the config written from it
// keeps the Go form.
func TestDownloadsHumanDurations(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if body := mainOf(t, e.page("GET", "/settings/downloads", nil, 200).Body.String()); !strings.Contains(body, `name="expire" value="7d"`) || strings.Contains(body, "0m0s") {
		t.Errorf("What to download does not show 7d:\n%s", body)
	}
	e.post("/settings/downloads/timing", url.Values{"wanted_grace": {"2d"}, "stall_timeout": {"1h30m"}, "expire": {"7 days"}})
	eff, err := settings.Effective(t.Context(), e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Approval.Expire.Std() != 168*time.Hour {
		t.Errorf("approval.expire %v, want 168h", eff.Approval.Expire)
	}
	if g, _ := wanted.Grace(t.Context(), e.st); g != 48*time.Hour {
		t.Errorf("grace %v, want 48h", g)
	}
	out, err := eff.Redacted()
	if err != nil || !strings.Contains(out, `expire = "168h0m0s"`) {
		t.Errorf("config after save (%v):\n%s", err, out)
	}
	body := mainOf(t, e.page("GET", "/settings/downloads", nil, 200).Body.String())
	if !strings.Contains(body, `name="wanted_grace" value="2d"`) || !strings.Contains(body, `name="stall_timeout" value="1h30m"`) || strings.Contains(body, "0m0s") {
		t.Errorf("saved values do not show in human form:\n%s", body)
	}
}
