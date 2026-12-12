// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// "Sync now" on Lists and "Scan this series' folder" on the series page: both wait for
// the run and say what it found.

func stepResult(name, summary string) *orchestrator.Result {
	return &orchestrator.Result{Stats: orchestrator.Stats{Steps: []orchestrator.Step{
		{Name: name, Status: orchestrator.StatusOK, Summary: summary}}}}
}

func redirectParams(t *testing.T, rec interface{ Header() http.Header }, wantPath, wantAt string) url.Values {
	t.Helper()
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Path != wantPath || u.Fragment != wantAt || q.Get("at") != wantAt {
		t.Fatalf("redirect %q, want %s#%s", u, wantPath, wantAt)
	}
	return q
}

func TestListsSyncNow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.result = stepResult("sync", "2 series (2 monitored)")
	rec := e.page("POST", "/settings/lists/sync", url.Values{}, http.StatusSeeOther)
	q := redirectParams(t, rec, "/settings/lists", "lists")
	if msg := q.Get("msg"); msg != "Synced: 2 series (2 monitored)" {
		t.Errorf("msg %q", msg)
	}
	if o := e.run.runs(); len(o) != 1 || o[0].Kind != orchestrator.KindSync || !o[0].Sync {
		t.Errorf("opts %+v", o)
	}
	rows, err := e.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "list.sync" || rows[0].Result != "ok" {
		t.Errorf("audit %+v", rows)
	}
}

func TestListsSyncNowStepFailed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.result = &orchestrator.Result{Stats: orchestrator.Stats{Steps: []orchestrator.Step{
		{Name: "sync", Status: orchestrator.StatusDegraded, Error: "anilist: unauthorized."}}}}
	rec := e.page("POST", "/settings/lists/sync", url.Values{}, http.StatusSeeOther)
	if got := redirectParams(t, rec, "/settings/lists", "lists").Get("err"); got != "Not synced: anilist: unauthorized" {
		t.Errorf("err %q", got)
	}
}

func TestSeriesScan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	folder := "/library/Bocchi the Rock!"
	if err := e.st.SetSeriesFolder(context.Background(), 130003, &folder, false); err != nil {
		t.Fatal(err)
	}
	e.run.result = stepResult("scan", "5 files, 5 present, 0 unknown")
	rec := e.page("POST", "/series/130003/scan", url.Values{}, http.StatusSeeOther)
	if msg := redirectParams(t, rec, "/series/130003", "folder").Get("msg"); msg != "Scanned: 5 files, 5 present, 0 unknown" {
		t.Errorf("msg %q", msg)
	}
	if tab := redirectParams(t, rec, "/series/130003", "folder").Get("tab"); tab != "settings" {
		t.Errorf("tab %q, want settings", tab)
	}
	e.page("POST", "/series/130003/scan", url.Values{"full": {"1"}}, http.StatusSeeOther)
	o := e.run.runs()
	if len(o) != 2 {
		t.Fatalf("runs %+v", o)
	}
	for i, full := range []bool{false, true} {
		if o[i].Kind != orchestrator.KindScan || !o[i].Scan || !slices.Equal(o[i].SeriesIDs, []int64{130003}) || o[i].FullScan != full {
			t.Errorf("run %d: %+v", i, o[i])
		}
	}
	rows, err := e.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "library.scan_series" || rows[0].Result != "ok" {
		t.Errorf("audit %+v", rows)
	}

	e.page("POST", "/series/999999/scan", url.Values{}, http.StatusNotFound)
	if n := len(e.run.runs()); n != 2 {
		t.Errorf("an unknown series ran: %d runs", n)
	}
}

func TestSeriesScanWithoutFolder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := e.page("POST", "/series/154587/scan", url.Values{}, http.StatusSeeOther)
	if got := redirectParams(t, rec, "/series/154587", "folder").Get("err"); got != "Not scanned: This series has no folder in the library yet." {
		t.Errorf("err %q", got)
	}
	if o := e.run.runs(); len(o) != 0 {
		t.Errorf("ran %+v", o)
	}
}

// While a run is in progress neither form runs anything, both say why and both are disabled.
func TestRunNowWhileBusy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	folder := "/library/Bocchi the Rock!"
	if err := e.st.SetSeriesFolder(context.Background(), 130003, &folder, false); err != nil {
		t.Fatal(err)
	}
	e.run.busy = true
	rec := e.page("POST", "/settings/lists/sync", url.Values{}, http.StatusSeeOther)
	if got := redirectParams(t, rec, "/settings/lists", "lists").Get("err"); !strings.HasPrefix(got, "Not synced: another run is in progress") {
		t.Errorf("sync err %q", got)
	}
	rec = e.page("POST", "/series/130003/scan", url.Values{}, http.StatusSeeOther)
	if got := redirectParams(t, rec, "/series/130003", "folder").Get("err"); !strings.HasPrefix(got, "Not scanned: another run is in progress") {
		t.Errorf("scan err %q", got)
	}
	if o := e.run.runs(); len(o) != 0 {
		t.Errorf("ran %+v", o)
	}
	for path, label := range map[string]string{"/settings/lists": "Sync now", "/series/130003?tab=settings": "Scan this series' folder"} {
		main := mainOf(t, e.page("GET", path, nil, http.StatusOK).Body.String())
		re := regexp.MustCompile(`<button type="submit" disabled>` + regexp.QuoteMeta(label) + `</button> <span class="muted">A run is in progress.</span>`)
		if !re.MatchString(main) {
			t.Errorf("%s: button not disabled: %s", path, main)
		}
	}
}

// The forms need the CSRF token of a session and, for a token, the scope of POST /plan/run.
func TestRunNowFormsAreGuarded(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	form := header("Content-Type", "application/x-www-form-urlencoded")
	tokens := scopeTokens(t, a)
	for _, target := range []string{"/settings/lists/sync", "/series/130003/scan"} {
		a.want(a.do("POST", target, "", cookie(c), form), http.StatusForbidden)
		a.want(a.do("POST", target, "csrf_token=wrong", cookie(c), form), http.StatusForbidden)
		for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
			a.want(a.do("POST", "/plan/run", "", tokens[sc], form), http.StatusForbidden)
			a.want(a.do("POST", target, "", tokens[sc], form), http.StatusForbidden)
		}
	}
}
