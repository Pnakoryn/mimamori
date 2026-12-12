// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// emptyHelp is the emptyhelp partial's opening around lead, the bold line.
func emptyHelp(lead string) string { return `<div class="empty"><strong>` + lead + `</strong>` }

// The empty states of the daily pages go through emptyhelp: a bold lead, a hint, a link when one exists.
func TestDailyEmptyStatesUseEmptyHelp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("approvals", func(t *testing.T) {
		e := newEnv(t)
		e.approveMode()
		if body := e.page("GET", "/approvals", nil, 200).Body.String(); !strings.Contains(body, emptyHelp("Nothing is waiting.")) {
			t.Errorf("approvals: no emptyhelp")
		}
	})

	t.Run("series list filter", func(t *testing.T) {
		e := newEnv(t)
		body := e.page("GET", "/series?q=no-such-show-zz", nil, 200).Body.String()
		if !strings.Contains(body, emptyHelp("No series match.")) || !strings.Contains(body, `<a class="btn" href="/series?view=`) {
			t.Errorf("series list: no emptyhelp with a link to /series")
		}
	})

	t.Run("preview", func(t *testing.T) {
		e := newEnv(t)
		e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true, Plan: &planner.Plan{Budget: 20}}
		e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
		e.srv.Wait()
		if body := e.page("GET", "/plan", nil, 200).Body.String(); !strings.Contains(body, emptyHelp("Nothing to download.")) {
			t.Errorf("preview: no emptyhelp")
		}
	})

	t.Run("run", func(t *testing.T) {
		e := newEnv(t)
		id, err := e.st.StartRun(ctx, "run", true, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if body := e.page("GET", "/decisions?run="+itoa(id), nil, 200).Body.String(); !strings.Contains(body, emptyHelp("No decision found.")) {
			t.Errorf("decisions of a run: no emptyhelp")
		}
	})

	t.Run("series without episodes", func(t *testing.T) {
		e := newEnv(t)
		if err := e.st.UpsertSeries(ctx, store.Series{ID: 901, TitleRomaji: "Unaired", Format: "TV", AiringStatus: "NOT_YET_RELEASED",
			ListStatus: "PLANNING", Monitored: true, UpdatedAt: testNow}); err != nil {
			t.Fatal(err)
		}
		if body := e.page("GET", "/series/901", nil, 200).Body.String(); !strings.Contains(body, emptyHelp("No episodes known yet.")) {
			t.Errorf("series: no emptyhelp")
		}
	})

	t.Run("dashboard", func(t *testing.T) {
		e := newEnv(t)
		body := e.dashboard()
		for _, lead := range []string{"Nothing is downloading.", "Nothing has been downloaded yet."} {
			if !strings.Contains(body, emptyHelp(lead)) {
				t.Errorf("dashboard: no emptyhelp for %q", lead)
			}
		}
	})
}

// The calendar marks today like the week guide and has no accent frame around it.
func TestCalendarTodayHasTheGuideMarker(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	e.srv.now = func() time.Time { return now }
	calendarSeries(t, e, 901, "The Show", 3, now.Add(4*time.Hour))
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	_, day, ok := strings.Cut(body, `aria-current="date"`)
	if !ok {
		t.Fatal("no day with aria-current=\"date\"")
	}
	day, _, _ = strings.Cut(day, "</li>")
	if !strings.Contains(day, `<span class="guide-today">today</span>`) {
		t.Errorf("today has no guide marker:\n%s", day)
	}
	css := readUI(t, "static/app.css")
	for _, rule := range regexp.MustCompile(`[^{}]*aria-current="date"[^{}]*\{[^}]*\}`).FindAllString(css, -1) {
		if regexp.MustCompile(`(outline|border)[a-z-]*:[^;]*--accent`).MatchString(rule) {
			t.Errorf("accent frame around today: %s", strings.TrimSpace(rule))
		}
	}
}

// formRe matches one form.
var formRe = regexp.MustCompile(`(?s)<form[ >].*?</form>`)

// One main button per form on the Settings tab, and one in the head of a series that is not followed.
func TestSeriesSettingsPrimaryButtons(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String())
	for _, f := range formRe.FindAllString(body, -1) {
		if n := strings.Count(f, `class="primary"`); n > 1 {
			t.Errorf("form with %d primary buttons:\n%s", n, f)
		}
	}

	e = followEnv(t, "a")
	if err := e.st.SetSeriesMonitored(context.Background(), 130003, false); err != nil {
		t.Fatal(err)
	}
	body = mainOf(t, e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String())
	_, head, ok := strings.Cut(body, `id="actions"`)
	if !ok {
		t.Fatal("no actions section")
	}
	head, _, _ = strings.Cut(head, "</section>")
	if n := strings.Count(head, `class="primary"`); n != 1 || !strings.Contains(head, `<button class="primary" type="submit">Follow</button>`) {
		t.Errorf("%d primary buttons in the head, want Follow only:\n%s", n, head)
	}
}

// Buttons on the series page say what they save; the tab dot is an image to assistive tech.
func TestSeriesPageButtonsAndTabDot(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet() // no folder is wanted: the Settings tab dot shows for an unmapped, monitored series only
	if err := e.st.SetSeriesMonitored(context.Background(), 130003, true); err != nil {
		t.Fatal(err)
	}
	for _, tab := range []string{"", "?tab=settings", "?tab=details"} {
		body := e.page("GET", "/series/130003"+tab, nil, 200).Body.String()
		if regexp.MustCompile(`<button[^>]*>\s*Save\s*</button>`).MatchString(body) {
			t.Errorf("%q: a button only says Save", tab)
		}
		for _, dot := range regexp.MustCompile(`<span class="dot"[^>]*>`).FindAllString(body, -1) {
			if strings.Contains(dot, "aria-label") && !strings.Contains(dot, `role="img"`) {
				t.Errorf("%q: tab dot %s has a label and no role", tab, dot)
			}
		}
	}
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); !strings.Contains(body, `<span class="dot" role="img"`) {
		t.Errorf("no tab dot rendered to check")
	}
}

// The bulk reason on the series list has a visible label.
func TestBulkReasonHasLabel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series", nil, 200).Body.String()
	// The label wraps its input and sits above it.
	if !regexp.MustCompile(`(?s)<label class="stacked">Reason.*?<input name="reason"`).MatchString(body) {
		t.Errorf("bulk reason input has no label")
	}
}

// The confirmation page has a crumb back to the page it was opened from.
func TestConfirmIgnoreHasCrumb(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "scope": {"all"}}, 200).Body.String()
	if !strings.Contains(body, `<p class="crumb"><a href="/series/130003`) {
		t.Errorf("series confirmation: no crumb to the series")
	}
	body = e.page("POST", "/ignore", url.Values{"action": {"skip"}, "series": {"130003", "154587"}}, 200).Body.String()
	if !strings.Contains(body, `<p class="crumb"><a href="/series`) || !strings.Contains(body, `Series</a></p>`) {
		t.Errorf("list confirmation: no crumb to the series list")
	}
}
