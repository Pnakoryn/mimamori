// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func (e *env) auditRows() []store.AuditEntry {
	e.t.Helper()
	rows, err := e.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

// An aborted health request must not become the cached answer for the dashboard or the doctor tool.
func TestHealthCancelledRequestIsNotCached(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Doctor = func(ctx context.Context) *doctor.Report {
		if err := ctx.Err(); err != nil {
			return &doctor.Report{Results: []doctor.Result{{Name: "nyaa", Status: doctor.Fail, Detail: err.Error()}}}
		}
		return &doctor.Report{Results: []doctor.Result{{Name: "config", Status: doctor.Pass, Detail: "ok"}}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the browser went to another page
	if rep := e.srv.doctorReport(ctx); len(rep.Results) != 1 || rep.Results[0].Status != doctor.Pass {
		t.Fatalf("cancelled request reached the check: %+v", rep.Results)
	}
	body := e.page("GET", "/ui/health", nil, 200).Body.String()
	if strings.Contains(body, "context canceled") {
		t.Errorf("health line shows the abort: %s", body)
	}
	for _, r := range (toolBackend{s: e.srv}).Doctor(context.Background()).Results {
		if strings.Contains(r.Detail, "canceled") {
			t.Errorf("doctor tool shows the abort: %+v", r)
		}
	}
}

func TestPostedBackFallsBackToDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := seedDuplicate(t, e)
	for _, back := range []string{"%zz", "//evil.example"} {
		before := len(e.auditRows())
		loc := e.post("/ignore", url.Values{"series": {"130003"}, "action": {"skip"}, "confirm": {"yes"}, "back": {back}})
		if !strings.HasPrefix(loc, "/series") || strings.Contains(loc, "evil") {
			t.Errorf("ignore back=%s redirects to %s", back, loc)
		}
		loc = e.post("/groups/add", url.Values{"name": {"Grp" + back[:2]}, "back": {back}})
		if !strings.HasPrefix(loc, "/groups") {
			t.Errorf("groups back=%s redirects to %s", back, loc)
		}
		if n := len(e.auditRows()) - before; n != 2 {
			t.Errorf("back=%s wrote %d activity rows, want 2", back, n)
		}
	}
	loc := e.post("/conflicts/"+itoa(c.ID)+"/dismiss", url.Values{"back": {"%zz"}})
	if !strings.HasPrefix(loc, "/?") {
		t.Errorf("dismiss redirects to %s", loc)
	}
	if n := len(e.auditRows()); n != 5 {
		t.Errorf("%d activity rows, want 5", n)
	}
}

func TestSeriesListLinksDropFlash(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series?msg=Saved&err=Bad&status=watching", nil, 200).Body.String()
	for _, l := range strings.Split(body, "href=\"") {
		l, _, _ = strings.Cut(l, "\"")
		if strings.HasPrefix(l, "/series?") && (strings.Contains(l, "msg=") || strings.Contains(l, "err=")) {
			t.Errorf("link %s carries the flash", l)
		}
	}
	if !strings.Contains(body, "view=table") {
		t.Error("no view toggle link")
	}
}

func TestFlashScriptReplacesState(t *testing.T) {
	t.Parallel()
	js, err := os.ReadFile("ui/static/submit.js")
	if err != nil || !strings.Contains(string(js), "history.replaceState") {
		t.Fatalf("submit.js lacks replaceState: %v", err)
	}
	base, err := os.ReadFile("ui/templates/_base.html")
	if err != nil || !strings.Contains(string(base), "/static/submit.js") {
		t.Fatalf("_base.html does not load submit.js: %v", err)
	}
}

// A refused save is "refused" whichever page group it comes from, also when the errors sit in a
// card inside a list (qBittorrent) and not in a top-level field.
func TestAuditRefusedSaveEveryGroup(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, rows []store.AuditEntry, action string) {
		t.Helper()
		if len(rows) != 1 || rows[0].Action != action || rows[0].Result != "refused" || rows[0].Detail == "" {
			t.Fatalf("rows = %+v, want one refused %s", rows, action)
		}
	}
	t.Run("settings", func(t *testing.T) {
		e := newEnv(t)
		e.page("POST", "/settings/connections/qbittorrent", url.Values{"qbittorrent_url": {"not a url"}}, 200)
		check(t, e.auditRows(), "credential.set")
	})
	t.Run("series", func(t *testing.T) {
		a, _ := doneEnv(t)
		a.want(a.uiPost("/series/1/complete", url.Values{"score": {"11"}}, uiSession(a)), 200)
		check(t, auditRows(t, a), "series.complete")
	})
	t.Run("wizard", func(t *testing.T) {
		w, _, e, _ := freshWizard(t)
		w.want(w.do("GET", "/setup", nil), 200) // issues the setup code
		w.want(w.do("POST", "/setup/1", url.Values{"setup_code": {w.srv.setupCode}, "password": {"short"},
			"password_again": {"short"}}), 200)
		check(t, e.auditRows(), "setup.save")
	})
}

// A save that stored something before its error ("Saved, but ...") is not "refused".
func TestMarkRefusedSkipsPartialSave(t *testing.T) {
	t.Parallel()
	run := func(errs formErrs) string {
		aw := &route.AuditWriter{ResponseWriter: httptest.NewRecorder()}
		markRefused(aw, struct{ Errs formErrs }{errs})
		return aw.Refused
	}
	if got := run(formErrs{"": "Not saved: bad"}); got == "" {
		t.Error("a refused save was not marked")
	}
	partial := formErrs{"": "Saved, but AniList did not accept the token"}
	partial.partial()
	if got := run(partial); got != "" {
		t.Errorf("partial save marked refused: %q", got)
	}
}

func TestAuditRecordsRefusedSave(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// a save that fails validation: the form comes back with errors, nothing is stored
	e.page("POST", "/settings/downloads", url.Values{"preset": {"nonsense"}, "per_day": {"x"}}, 200)
	rows := e.auditRows()
	if len(rows) != 1 || rows[0].Result != "refused" || rows[0].Detail == "" {
		t.Fatalf("refused save rows = %+v", rows)
	}
	e.post("/settings", validSettings())
	rows = e.auditRows()
	if len(rows) != 2 || rows[0].Result != "ok" && rows[1].Result != "ok" {
		t.Fatalf("rows = %+v", rows)
	}
}

// A running doctor blocks neither cachedReport nor lastTest, and a second caller waits for it
// instead of starting another run.
func TestDoctorRunsOutsideHealthLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var calls atomic.Int32
	e.srv.o.Doctor = func(context.Context) *doctor.Report {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return &doctor.Report{Results: []doctor.Result{{Name: "config", Status: doctor.Pass, Detail: "ok"}}}
	}
	ctx := context.Background()
	reps := make(chan *doctor.Report, 2)
	go func() { reps <- e.srv.doctorReport(ctx) }()
	<-started
	go func() { reps <- e.srv.doctorReport(ctx) }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if e.srv.cachedReport() != nil {
			t.Error("cachedReport returned a report before the first run ended")
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cachedReport waited for the running doctor")
	}
	time.Sleep(50 * time.Millisecond) // let the second caller reach the wait
	close(release)
	for range 2 {
		if rep := <-reps; rep == nil || len(rep.Results) != 1 {
			t.Fatalf("report = %+v", rep)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("doctor ran %d times, want 1", n)
	}
}

// A /doctor request cancelled while the first run is still going has no report to show: the page
// must return without a panic.
func TestDoctorPageCancelledWaiterWithoutReport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	e.srv.o.Doctor = func(context.Context) *doctor.Report {
		started <- struct{}{}
		<-release
		return &doctor.Report{}
	}
	go e.srv.doctorReport(context.Background())
	<-started
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequestWithContext(ctx, "GET", "/doctor", nil)
	if err := e.srv.doctorPage(httptest.NewRecorder(), r); err != nil {
		t.Fatal(err)
	}
}
