// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestBulkIgnoreReturnsToTheFilteredList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	addOVA(t, e)
	list := "/series?q=bo&status=all&view=table"
	body := e.page("GET", list+"&msg=done", nil, 200).Body.String()
	if !strings.Contains(body, `name="back" value="/series?q=bo&amp;status=all&amp;view=table"`) {
		t.Errorf("the bulk form carries no back URL:\n%s", body)
	}
	// A refused action shows the list as it was filtered.
	refused := e.page("POST", "/ignore", url.Values{"action": {"skip"}, "back": {list}}, http.StatusOK).Body.String()
	if !strings.Contains(refused, `name="back" value="/series?q=bo&amp;status=all&amp;view=table"`) || !strings.Contains(refused, "Tick at least one series.") {
		t.Errorf("the refused list lost its filters or the error:\n%s", refused)
	}
	// The confirmation passes it on and cancels to it.
	page := e.page("POST", "/ignore", url.Values{"action": {"skip"}, "specials": {"1"}, "back": {list}}, http.StatusOK).Body.String()
	if !strings.Contains(page, `name="back" value="/series?q=bo&amp;status=all&amp;view=table"`) {
		t.Errorf("confirmation lacks back:\n%s", page)
	}
	// Anything but a series list URL falls back to /series.
	for _, bad := range []string{"//evil.example/", "https://evil.example/", "/settings", ""} {
		body := e.page("POST", "/ignore", url.Values{"action": {"skip"}, "back": {bad}}, http.StatusOK).Body.String()
		if strings.Contains(body, "evil.example") {
			t.Errorf("back %q is passed on:\n%s", bad, body)
		}
	}
}

func TestConflictDismissStaysOnTheConflictsPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	c, err := e.st.RecordIDConflict(context.Background(), store.IDConflict{Kind: store.ConflictTaken, Namespace: "anilist",
		ExternalID: "154587", SeriesID: 130003, OtherSeriesID: 154587, Source: "list:mal", Detail: "sources disagree"})
	if err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/diagnostics/conflicts", nil, 200).Body.String()
	if !strings.Contains(body, `name="back" value="/diagnostics/conflicts"`) {
		t.Fatalf("dismiss form lacks back:\n%s", body)
	}
	rec := e.page("POST", "/conflicts/"+itoa(c.ID)+"/dismiss", url.Values{"back": {"/diagnostics/conflicts"}}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/diagnostics/conflicts?") {
		t.Errorf("redirect %q", loc)
	}
}

func TestSeriesHeaderLinksGatesAndIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	for _, w := range []string{`href="/series/130003?tab=details#gates"`, `href="/series/130003?tab=details#ids"`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(body, `<span class="badge">own</span>`) {
		t.Error("own badge without overrides")
	}
	if err := e.st.SetSeriesGates(context.Background(), 130003, []byte(`{"list_progress":{"enabled":false}}`)); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); !strings.Contains(body, `<span class="badge">own</span>`) {
		t.Error("no own badge with overrides")
	}
}

func TestCalendarHeadingNamesMonthAndYear(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for week, want := range map[string]string{
		"2026-11-23": `<h2 id="week-title">23 – 29 Nov 2026</h2>`,
		"2026-10-26": `<h2 id="week-title">26 Oct – 1 Nov 2026</h2>`,
		"2026-12-29": `<h2 id="week-title">28 Dec 2026 – 3 Jan 2027</h2>`,
	} {
		if body := e.page("GET", "/calendar?week="+week, nil, 200).Body.String(); !strings.Contains(body, want) {
			t.Errorf("week %s: want %q", week, want)
		}
	}
}
