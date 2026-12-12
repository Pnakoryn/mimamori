// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func ip(n int) *int { return &n }

func TestNewEpBar(t *testing.T) {
	t.Parallel()
	known := newEpBar(api.SeriesView{Episodes: ip(12), NextAiringEp: ip(11), AiringStatus: "RELEASING", Progress: 5}, 8)
	want := epBar{Scale: 12, Aired: 10, OnDisk: 8, Watched: 5, Label: "Watched 5 · 8 on disk · 12 eps (10 aired)"}
	if known != want {
		t.Errorf("known: got %+v want %+v", known, want)
	}

	open := newEpBar(api.SeriesView{AiringStatus: "RELEASING", NextAiringEp: ip(4), Progress: 2}, 5)
	if open.Scale != 5 || !open.Open || !strings.Contains(open.Label, "? eps") {
		t.Errorf("open: %+v", open)
	}

	clamped := newEpBar(api.SeriesView{Episodes: ip(12), AiringStatus: "FINISHED", Progress: 15}, 14)
	if clamped.Watched != 12 || clamped.OnDisk != 12 ||
		!strings.Contains(clamped.Label, "Watched 15") || !strings.Contains(clamped.Label, "14 on disk") {
		t.Errorf("clamped: %+v", clamped)
	}
	if strings.Contains(clamped.Label, "aired") {
		t.Errorf("aired equals total, label: %q", clamped.Label)
	}

	if b := newEpBar(api.SeriesView{Episodes: ip(12), Progress: 6}, 2); b.Watched != 6 || b.OnDisk != 2 || strings.Contains(b.Label, "aired") {
		t.Errorf("watched beyond disk: %+v", b)
	}

	if b := newEpBar(api.SeriesView{}, 0); b.Scale != 1 || b.Aired != 0 || b.OnDisk != 0 || b.Watched != 0 {
		t.Errorf("edge: %+v", b)
	}
	if b := newEpBar(api.SeriesView{AiringStatus: "NOT_YET_RELEASED", Episodes: ip(12)}, 0); b.Aired != 0 || !strings.Contains(b.Label, "(0 aired)") {
		t.Errorf("not yet released: %+v", b)
	}
}

func renderEpBar(t *testing.T, e *env, b epBar) string {
	t.Helper()
	var buf bytes.Buffer
	tpl, err := e.srv.pageTemplate("series_list")
	if err != nil {
		t.Fatal(err)
	}
	if err := tpl.ExecuteTemplate(&buf, "epbar", b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestEpBarRender(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	out := renderEpBar(t, e, newEpBar(api.SeriesView{Episodes: ip(12), NextAiringEp: ip(11), Progress: 5}, 8))
	for _, s := range []string{`viewBox="0 0 12 1"`, `class="aired" x="0" y="0" width="10"`, `class="disk" x="0" y="0" width="8"`,
		`class="watched" x="0" y="0" width="5"`, `role="img"`, `aria-label="Watched 5 · 8 on disk · 12 eps (10 aired)"`} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in %s", s, out)
		}
	}
	if strings.Contains(out, "style=") {
		t.Error("style attribute")
	}

	out = renderEpBar(t, e, newEpBar(api.SeriesView{NextAiringEp: ip(4), Progress: 2}, 5))
	if !strings.Contains(out, `class="epbar open"`) {
		t.Errorf("open: %s", out)
	}
	out = renderEpBar(t, e, newEpBar(api.SeriesView{}, 0))
	if strings.Contains(out, `class="aired"`) || strings.Contains(out, `class="disk"`) || strings.Contains(out, `class="watched"`) {
		t.Errorf("edge draws a layer: %s", out)
	}
}

func TestEpBarPages(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cards := e.page("GET", "/series?status=all&view=cards", nil, 200).Body.String()
	if c := cardOf(t, cards, "Bocchi"); !strings.Contains(c, `class="epbar`) || strings.Contains(c, "<meter") {
		t.Errorf("card: %s", c)
	}
	table := e.page("GET", "/series?status=all&view=table", nil, 200).Body.String()
	series := e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(table, `class="epbar`) || !strings.Contains(series, `class="epbar`) || strings.Contains(series, "of 12 on disk") {
		t.Error("table or series page lacks the bar, or the series page says \"of 12 on disk\"")
	}
	for _, b := range []string{cards, table, series} {
		if strings.Contains(b, `style="`) {
			t.Error("style attribute in response")
		}
	}
}
