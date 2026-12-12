// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// failedSyncStats are the stats of a run whose list sync failed and that went on.
func failedSyncStats() orchestrator.Stats {
	return orchestrator.Stats{Steps: []orchestrator.Step{
		{Name: "sync", Status: orchestrator.StatusDegraded, Error: "anilist: 502 Bad Gateway"},
		{Name: "plan", Status: orchestrator.StatusOK},
	}}
}

// A run in which a step failed without stopping it is "degraded", with the step named, in
// /runs, on its page and in GET /api/runs; a clean run still says "ok".
func TestRunDegradedStatus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clean := e.finishRun("run", orchestrator.Stats{Steps: []orchestrator.Step{{Name: "sync", Status: orchestrator.StatusOK}}}, "")
	bad := e.finishRun("run", failedSyncStats(), "")

	list := mainOf(t, e.page("GET", "/runs", nil, 200).Body.String())
	if !strings.Contains(list, `<span class="badge warn">degraded</span> <span class="muted small">failed: sync</span>`) {
		t.Errorf("/runs does not show the degraded run with its step:\n%s", list)
	}
	if !strings.Contains(list, `<span class="badge ok">ok</span>`) {
		t.Errorf("/runs does not show the clean run as ok:\n%s", list)
	}

	page := mainOf(t, e.page("GET", "/runs/"+itoa(bad), nil, 200).Body.String())
	for _, want := range []string{`<span class="badge warn">degraded</span>`, "The run went on after a step failed: sync.", "anilist: 502 Bad Gateway"} {
		if !strings.Contains(page, want) {
			t.Errorf("run page misses %q", want)
		}
	}
	if page := mainOf(t, e.page("GET", "/runs/"+itoa(clean), nil, 200).Body.String()); !strings.Contains(page, `<span class="badge ok">ok</span>`) ||
		strings.Contains(page, "degraded") {
		t.Errorf("clean run page:\n%s", page)
	}

	var runs []api.RunView
	e.do("GET", "/api/runs", nil, 200, &runs)
	got := map[int64]api.RunView{}
	for _, r := range runs {
		got[r.ID] = r
	}
	if r := got[bad]; r.Status != "degraded" || len(r.Degraded) != 1 || r.Degraded[0] != "sync" {
		t.Errorf("API degraded run %+v", r)
	}
	if r := got[clean]; r.Status != "ok" || r.Degraded != nil {
		t.Errorf("API clean run %+v", r)
	}
}

// A run whose sources did not answer is degraded by its plan; a failed run stays failed.
func TestRunDegradedBySourceAndFailed(t *testing.T) {
	t.Parallel()
	src := api.NewRunView(store.Run{ID: 1, FinishedAt: &testNow, StatsJSON: `{"steps":[{"name":"plan","status":"ok"}],"errors":["plan: nyaa: timeout"]}`})
	if src.Status != "degraded" || len(src.Degraded) != 1 || src.Degraded[0] != "plan" {
		t.Errorf("source failure %+v", src)
	}
	failed := api.NewRunView(store.Run{ID: 2, FinishedAt: &testNow, Error: "plan: boom",
		StatsJSON: `{"steps":[{"name":"sync","status":"degraded"}]}`})
	if failed.Status != "failed" {
		t.Errorf("failed run %+v", failed)
	}
}

// A plan preview after a failed list sync says so above the (empty) result.
func TestPlanPreviewWarnsOfFailedSync(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true,
		Stats: failedSyncStats(), Plan: &planner.Plan{Budget: 20}}
	e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
	e.srv.Wait()
	body := e.page("GET", "/plan", nil, 200).Body.String()
	for _, want := range []string{"The list sync failed: anilist: 502 Bad Gateway. The plan uses the last synced list.", "Nothing to download."} {
		if !strings.Contains(body, want) {
			t.Errorf("preview misses %q", want)
		}
	}
}

// An ignored folder leaves the unmapped list and the "Needs you" count, shows under "Ignored
// folders", and "Undo" brings it back.
func TestIgnoreFolder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	ctx := context.Background()
	for _, p := range []string{"Mystery Show", "Mystery Show/Extras", "Other Show"} {
		if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: p, Method: store.FolderNone, ScannedAt: testNow}); err != nil {
			t.Fatal(err)
		}
	}
	unmapped := func() []string {
		t.Helper()
		var lib api.LibrarySummary
		e.do("GET", "/api/library", nil, 200, &lib)
		return lib.Unmapped
	}
	if dash := e.dashboard(); !strings.Contains(dash, `Needs you <span class="count">3</span>`) { // the sub-folder counts too

		t.Fatalf("dashboard before ignoring:\n%s", mainOf(t, dash))
	}
	folders := mainOf(t, e.page("GET", "/folders", nil, 200).Body.String())
	if !strings.Contains(folders, "Not anime: ignore this folder") || strings.Contains(folders, "Ignored folders") {
		t.Errorf("folders before ignoring:\n%s", folders)
	}

	if loc := e.post("/folders/ignore", url.Values{"folder": {"Mystery Show"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("ignore redirect %q", loc)
	}
	if got := unmapped(); len(got) != 1 || got[0] != "Other Show" {
		t.Errorf("unmapped after ignoring = %v", got)
	}
	if dash := e.dashboard(); !strings.Contains(dash, `Needs you <span class="count">1</span>`) || strings.Contains(mainOf(t, dash), "Mystery Show") {
		t.Errorf("dashboard after ignoring:\n%s", mainOf(t, dash))
	}
	folders = mainOf(t, e.page("GET", "/folders", nil, 200).Body.String())
	i := strings.Index(folders, "Ignored folders")
	if i < 0 || strings.Contains(folders[:i], "Mystery Show") || !strings.Contains(folders[i:], "<code>Mystery Show</code>") ||
		!strings.Contains(folders[i:], ">Undo</button>") {
		t.Errorf("folders after ignoring:\n%s", folders)
	}

	e.page("POST", "/folders/ignore", url.Values{"folder": {"No Such Folder"}}, http.StatusBadRequest)
	e.page("POST", "/folders/unignore", url.Values{"folder": {"Other Show"}}, http.StatusBadRequest)

	e.post("/folders/unignore", url.Values{"folder": {"Mystery Show"}})
	if got := unmapped(); len(got) != 3 {
		t.Errorf("unmapped after undo = %v", got)
	}
	if folders := mainOf(t, e.page("GET", "/folders", nil, 200).Body.String()); strings.Contains(folders, "Ignored folders") {
		t.Errorf("folders after undo:\n%s", folders)
	}
}

// A token that was never used has no latest action: "never", not the age of the zero time.
func TestTokenNeverUsed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := e.st.CreateAPIToken(context.Background(), "fresh", strings.Repeat("ab", 32), store.ScopeRead, testNow); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/settings/system", nil, 200).Body.String()
	if !strings.Contains(body, `<td data-label="Latest action">never</td>`) {
		t.Errorf("latest action of a new token:\n%s", body)
	}
	if strings.Contains(body, "106751d") {
		t.Error("the zero time is rendered as an age")
	}
}

func TestAgoZeroTime(t *testing.T) {
	t.Parallel()
	if got := agoString(testNow, time.Time{}); got != "never" {
		t.Errorf("agoString(zero) = %q, want never", got)
	}
	if got := agoString(testNow, testNow.Add(-3*time.Hour)); got != "3h 0m ago" {
		t.Errorf("agoString(3h) = %q", got)
	}
}
