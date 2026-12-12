// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// No page loads the decision log: the series page (every tab), the episode detail and
// the run page show the search form, not the decisions; the search finds them.
func TestPagesLoadNoDecisions(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	run, _ := e.st.StartRun(context.Background(), "run", false, testNow)
	e.decide(run, "aa", "[Grp] Bocchi 03 zz874", store.VerdictRejected, 3, 3, "below the minimum resolution zz874")
	for path, search := range map[string]bool{"/series/130003": false, "/series/130003?tab=settings": false,
		"/series/130003?tab=details": true, "/series/130003?episode=3": false, "/series/130003?tab=details&episode=3": false, "/runs/" + itoa(run): true} {
		m := mainOf(t, e.page("GET", path, nil, 200).Body.String())
		if strings.Contains(m, "zz874") || strings.Contains(m, ">aa<") {
			t.Errorf("GET %s shows a decision:\n%s", path, m)
		}
		if search && !strings.Contains(m, `action="/decisions"`) {
			t.Errorf("GET %s: no decision search", path)
		}
	}
	m := mainOf(t, e.page("GET", "/series/130003?episode=3", nil, 200).Body.String())
	if !strings.Contains(m, `href="/decisions?series=130003&amp;episode=3"`) {
		t.Errorf("episode detail: no link to its decisions")
	}
	body := e.page("GET", "/decisions?series=130003&episode=3", nil, 200).Body.String()
	if !strings.Contains(body, "below the minimum resolution zz874") || !strings.Contains(body, "[Grp] Bocchi 03 zz874") {
		t.Errorf("the search does not find the decision:\n%s", mainOf(t, body))
	}
}

// The search narrows by series, episode and title, pages by 50, says in plain words when it
// finds nothing, and answers htmx with the results alone.
func TestDecisionSearch(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	for i := range 55 {
		e.decide(run, fmt.Sprintf("h%02d", i), fmt.Sprintf("[Grp] Bocchi %02d", i%12+1), store.VerdictRejected, i%12+1, i%12+1, "reason "+itoa(int64(i)))
	}
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "ff", Source: "nyaa", Title: "[Other] Frieren 01"}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveDecisions(ctx, []store.Decision{{RunID: run, InfoHash: "ff", SeriesID: ptr(int64(154587)), Verdict: store.VerdictPicked}}); err != nil {
		t.Fatal(err)
	}
	rows := func(body string) int { return strings.Count(body, `<td data-label="Run">`) }

	first := mainOf(t, e.page("GET", "/decisions?series=130003", nil, 200).Body.String())
	if n := rows(first); n != 50 || !strings.Contains(first, `href="/decisions?page=2&amp;series=130003"`) || strings.Contains(first, "Frieren") {
		t.Errorf("series, page 1: %d rows, want 50 of Bocchi and a link to page 2", n)
	}
	second := mainOf(t, e.page("GET", "/decisions?series=130003&page=2", nil, 200).Body.String())
	if n := rows(second); n != 5 || !strings.Contains(second, ">Newer<") || strings.Contains(second, ">Older<") {
		t.Errorf("series, page 2: %d rows, want 5 and a link back only", n)
	}
	if n := rows(e.page("GET", "/decisions?series=130003&episode=2", nil, 200).Body.String()); n != 5 {
		t.Errorf("episode 2: %d rows, want 5", n) // i = 1, 13, 25, 37, 49
	}
	if body := e.page("GET", "/decisions?q=frieren", nil, 200).Body.String(); rows(body) != 1 || !strings.Contains(body, "[Other] Frieren 01") {
		t.Errorf("title: want the one Frieren release")
	}
	empty := mainOf(t, e.page("GET", "/decisions?series=130003&q=nothing-like-this", nil, 200).Body.String())
	if !strings.Contains(empty, emptyHelp("No decision found.")) || !strings.Contains(empty, "the last 2 days") {
		t.Errorf("empty search: no plain-words answer:\n%s", empty)
	}
	e.page("GET", "/decisions?episode=x", nil, http.StatusBadRequest)
	// Episode and page take 32 bits, so the page offset cannot overflow.
	e.page("GET", "/decisions?page=9223372036854775807", nil, http.StatusBadRequest)
	e.page("GET", "/decisions?episode=4294967296", nil, http.StatusBadRequest)

	req := httptest.NewRequestWithContext(t.Context(), "GET", "/decisions?q=frieren", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if body := rec.Body.String(); rec.Code != 200 || strings.Contains(body, "<main") || !strings.Contains(body, "[Other] Frieren 01") {
		t.Errorf("htmx: %d, want the results alone:\n%s", rec.Code, body)
	}
}

// The readers of the log after a prune: the search of a pruned run says why it is
// empty, explain says the log keeps 2 days, and the blocking cause still reads the series'
// latest run, however old.
func TestDecisionReadersAfterPrune(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	old, _ := e.st.StartRun(ctx, "run", false, testNow.Add(-5*24*time.Hour))
	e.decide(old, "aa", "[Grp] Bocchi 05", store.VerdictRejected, 5, 5, "below the minimum resolution")
	latest, _ := e.st.StartRun(ctx, "run", false, testNow.Add(-3*24*time.Hour))
	e.decide(latest, "bb", "[Grp] Bocchi 03", store.VerdictSkipped, 3, 3, "run cap: at most 2 downloads per run")
	n, err := e.st.PruneDecisions(ctx, testNow.Add(-orchestrator.DecisionRetention))
	if err != nil || n != 1 {
		t.Fatalf("prune: %d %v, want the old run's decision", n, err)
	}

	m := mainOf(t, e.page("GET", "/decisions?run="+itoa(old), nil, 200).Body.String())
	if !strings.Contains(m, emptyHelp("No decision found.")) || !strings.Contains(m, "older ones are deleted") {
		t.Errorf("search of a pruned run: no plain-words answer:\n%s", m)
	}
	var x ledger.Explanation
	e.do("GET", "/api/explain?series=130003&episode=5", nil, 200, &x)
	if len(x.Decisions) != 0 || !strings.Contains(x.Summary, "(the log keeps the last 2 days)") {
		t.Errorf("explain episode 5 after the prune: %d decisions, %q", len(x.Decisions), x.Summary)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Cause == nil || d.Cause.Kind != api.CauseLimit || d.Cause.Ranges != "3" {
		t.Errorf("cause %+v, want the limit of the latest run (3 days old) holding episode 3", d.Cause)
	}
	e.do("GET", "/api/explain?series=130003&episode=3", nil, 200, &x)
	if len(x.Decisions) != 1 || x.Decisions[0].RunID != latest {
		t.Errorf("explain episode 3: %+v, want the latest run's decision", x.Decisions)
	}
}
