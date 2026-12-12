// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// The run page lists the picks of the run without a search, shows its counters as plain
// data and, for a run without decisions, says they are no longer kept.
func TestRunPageListsPicks(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	e.decide(run, "a1", "[Grp] Bocchi 03 pick-one", store.VerdictPicked, 3, 3)
	e.decide(run, "a2", "[Grp] Bocchi 04-05 pick-two", store.VerdictPicked, 4, 5)
	for _, h := range []string{"r1", "r2", "r3"} {
		e.decide(run, h, "[Grp] Bocchi 09 rejected-"+h, store.VerdictRejected, 9, 9, "too small")
	}
	if err := e.st.FinishRun(ctx, run, testNow, map[string]int{"Picks": 2}, ""); err != nil {
		t.Fatal(err)
	}
	m := mainOf(t, e.page("GET", "/runs/"+itoa(run), nil, 200).Body.String())
	for _, want := range []string{"pick-one", "pick-two", "episode 3", "episodes 4–5"} {
		if !strings.Contains(m, want) {
			t.Errorf("run page lacks %q:\n%s", want, m)
		}
	}
	if strings.Contains(m, "rejected-r") || strings.Contains(m, `class="chip"`) {
		t.Errorf("run page shows a rejected decision or a chip:\n%s", m)
	}

	bare, _ := e.st.StartRun(ctx, "run", false, testNow.Add(-orchestrator.DecisionRetention-time.Hour))
	if m := mainOf(t, e.page("GET", "/runs/"+itoa(bare), nil, 200).Body.String()); !strings.Contains(m, "This run's decisions are no longer kept (2 days).") {
		t.Errorf("run without decisions: no pruned notice:\n%s", m)
	}
}

// The bulk bar is disabled until a row is ticked, its checkboxes sit in labels, and an empty
// bulk action is still refused.
func TestSeriesListBulkBarDisabled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	list := "/series?status=all&view=table"
	m := mainOf(t, e.page("GET", list, nil, 200).Body.String())
	for _, want := range []string{`<fieldset class="bulk" data-bulk disabled>`, `/static/bulk.js`, `<label class="hit"><input type="checkbox" name="series"`, "0 selected"} {
		if !strings.Contains(m, want) {
			t.Errorf("series list lacks %q", want)
		}
	}
	body := e.page("POST", "/ignore", url.Values{"action": {"skip"}, "back": {list}}, 200).Body.String()
	wantFormAlert(t, body, "Tick at least one series.")
	if !strings.Contains(body, "<noscript>") {
		t.Errorf("refused list without ticks has no noscript bulk copy")
	}

	// A refused bulk action with a series ticked keeps the fieldset enabled: no second copy.
	body = e.page("POST", "/ignore", url.Values{"action": {"skip"}, "series": {"130003"}, "format": {"BOGUS"}, "back": {list}}, 200).Body.String()
	m = mainOf(t, body)
	if strings.Contains(m, "<noscript>") || strings.Count(m, `name="reason"`) != 1 {
		t.Errorf("refused list with a tick: noscript copy or %d reason inputs:\n%s", strings.Count(m, `name="reason"`), m)
	}
}

// A run that started within DecisionRetention and judged nothing is not "pruned".
func TestRunPageNoDecisionsNotice(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	fresh, _ := e.st.StartRun(ctx, "run", false, testNow)
	if m := mainOf(t, e.page("GET", "/runs/"+itoa(fresh), nil, 200).Body.String()); strings.Contains(m, "no longer kept") || !strings.Contains(m, "This run picked no release.") {
		t.Errorf("fresh run without decisions:\n%s", m)
	}
	old, _ := e.st.StartRun(ctx, "run", false, testNow.Add(-orchestrator.DecisionRetention-time.Hour))
	if m := mainOf(t, e.page("GET", "/runs/"+itoa(old), nil, 200).Body.String()); !strings.Contains(m, "no longer kept (2 days)") {
		t.Errorf("old run without decisions:\n%s", m)
	}
}

// The search page does not mention the query budget.
func TestSearchPageNoQueryBudget(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	if body := mainOf(t, m.page("GET", "/series/130003/search", nil, 200).Body.String()); strings.Contains(body, "query budget") {
		t.Errorf("search page mentions the query budget:\n%s", body)
	}
}

// A change to approval.expire through the combined timing form is in the audit entry.
func TestTimingAuditNamesExpire(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/settings/downloads/timing", url.Values{"wanted_grace": {"24h"}, "stall_timeout": {"2h"}, "expire": {"7d"}})
	for _, r := range e.auditRows() {
		if r.Action == "settings.timing" && strings.Contains(string(r.Args), "expire") {
			return
		}
	}
	t.Errorf("no settings.timing audit entry names expire: %+v", e.auditRows())
}
