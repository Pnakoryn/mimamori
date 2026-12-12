// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// queue puts n pending picks for Bocchi episodes 3.. in the queue and returns their IDs.
func (e *env) queue(n int) []int64 {
	e.t.Helper()
	var ids []int64
	for i := 0; i < n; i++ {
		hash := strings.Repeat(string(rune('a'+i)), 40)
		from, to := 3+i, 3+i
		id, err := e.st.InsertApproval(context.Background(), store.Approval{
			SeriesID: 130003, InfoHash: hash, Title: "[SubsPlease] Bocchi the Rock! - 0" + string(rune('3'+i)) + " (1080p).mkv",
			Link: "https://nyaa.test/download/" + hash + ".torrent", Group: "SubsPlease", Size: 700 << 20, Seeders: 40,
			Episodes: []int{3 + i}, EpFrom: &from, EpTo: &to, Reasons: []string{"best group", "1080p"},
			CreatedAt: testNow, ExpiresAt: testNow.Add(24 * time.Hour)})
		if err != nil {
			e.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func (e *env) approveMode() {
	// Adding a download creates the series folder under library_root, so it needs a real root.
	e.cfg.Mode, e.cfg.LibraryRoot = config.ModeApprove, e.t.TempDir()
}

func TestApprovalsAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	ids := e.queue(4)

	var list []api.ApprovalView
	e.do("GET", "/api/approvals", nil, 200, &list)
	if len(list) != 4 || list[0].SeriesTitle != "Bocchi the Rock!" || list[0].Status != "pending" ||
		len(list[0].Reasons) != 2 || list[0].Episodes[0] != 3 || list[0].Group != "SubsPlease" {
		t.Fatalf("list %+v", list)
	}
	e.errorOf("GET", "/api/approvals?status=banana", nil, 400)
	if len(e.dl.adds) != 0 {
		t.Fatal("the client was called by listing")
	}

	var d api.DecisionBody
	e.do("POST", "/api/approvals/"+itoa(ids[0])+"/approve", nil, 200, &d)
	if d.Approval.Status != "approved" || d.Action != "added" || len(e.dl.adds) != 1 || e.dl.adds[0].SavePath == "" {
		t.Fatalf("approve: %+v, adds %+v", d, e.dl.adds)
	}
	if ds, _ := e.st.ListDownloads(context.Background()); len(ds) != 1 || ds[0].EpFrom == nil || *ds[0].EpFrom != 3 {
		t.Errorf("downloads %+v", ds)
	}
	e.errorOf("POST", "/api/approvals/"+itoa(ids[0])+"/approve", nil, http.StatusConflict)
	e.errorOf("POST", "/api/approvals/99/approve", nil, http.StatusNotFound)
	if len(e.dl.adds) != 1 {
		t.Fatalf("adds %d", len(e.dl.adds))
	}

	e.do("POST", "/api/approvals/"+itoa(ids[1])+"/reject", map[string]string{"mode": "skip"}, 200, &d)
	if d.Approval.Status != "rejected" {
		t.Errorf("reject: %+v", d)
	}
	recs, _ := ledger.Load(context.Background(), e.st, 130003)
	if r := recs[130003][4]; r.State != ledger.Skipped || r.Reason != approval.RejectReason {
		t.Errorf("ledger after reject: %+v", r)
	}

	var b api.BatchBody
	e.do("POST", "/api/approvals/approve-all", nil, 200, &b)
	if b.Decided != 2 || len(b.Failed) != 0 || len(e.dl.adds) != 3 {
		t.Errorf("approve all: %+v, adds %d", b, len(e.dl.adds))
	}
	e.do("GET", "/api/approvals?status=all", nil, 200, &list)
	if len(list) != 4 {
		t.Errorf("all: %d", len(list))
	}
	e.do("GET", "/api/approvals", nil, 200, &list)
	if len(list) != 0 {
		t.Errorf("pending: %d", len(list))
	}
	var st api.StatusBody
	e.do("GET", "/api/status", nil, 200, &st)
	if st.Mode != config.ModeApprove || st.Pending != 0 || st.DryRun {
		t.Errorf("status %+v", st)
	}

	// Reject all.
	e.queue(0)
	_, err := e.st.InsertApproval(context.Background(), store.Approval{SeriesID: 154587, InfoHash: strings.Repeat("f", 40), Title: "Frieren",
		Episodes: []int{5}, CreatedAt: testNow, ExpiresAt: testNow.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	e.do("POST", "/api/approvals/reject-all", nil, 200, &b)
	if b.Decided != 1 {
		t.Errorf("reject all: %+v", b)
	}
}
func TestApprovalsNeedANonDryRunMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ids := e.queue(1)
	e.cfg.Mode = config.ModeDryRun
	e.errorOf("POST", "/api/approvals/"+itoa(ids[0])+"/approve", nil, http.StatusConflict)
	if len(e.dl.adds) != 0 {
		t.Error("added in dry run")
	}
	// Rejecting is fine: it only touches our own records.
	e.do("POST", "/api/approvals/"+itoa(ids[0])+"/reject", nil, 200, nil)
}

func TestApprovalsPageAndForms(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	ids := e.queue(2)
	body := e.page("GET", "/approvals", nil, 200).Body.String()
	for _, w := range []string{"Waiting for a decision", "Approve all", "best group", "SubsPlease", "Bocchi the Rock!",
		"Approve mode."} {
		if !strings.Contains(body, w) {
			t.Errorf("approvals page lacks %q", w)
		}
	}
	if !strings.Contains(e.page("GET", "/", nil, 200).Body.String(), "Awaiting approval") {
		t.Error("the dashboard does not show the queue")
	}
	loc := e.post("/approvals/"+itoa(ids[0])+"/approve", url.Values{})
	if !strings.Contains(loc, "Approved+and+added") || len(e.dl.adds) != 1 {
		t.Errorf("approve: %q, adds %d", loc, len(e.dl.adds))
	}
	loc = e.post("/approvals/"+itoa(ids[0])+"/approve", url.Values{})
	if !strings.Contains(loc, "err=") || len(e.dl.adds) != 1 {
		t.Errorf("second approve: %q, adds %d", loc, len(e.dl.adds))
	}
	loc = e.post("/approvals/"+itoa(ids[1])+"/reject", url.Values{"mode": {"skip"}})
	if !strings.Contains(loc, "Rejected") {
		t.Errorf("reject: %q", loc)
	}
	if !strings.HasSuffix(loc, "/approvals") && !strings.Contains(loc, "/approvals?") {
		t.Errorf("reject redirects to %q", loc)
	}
	if body := e.page("GET", "/approvals", nil, 200).Body.String(); !strings.Contains(body, "Nothing is waiting") {
		t.Errorf("page after the decisions:\n%s", body)
	}
	if body := e.page("GET", "/approvals?show=decided", nil, 200).Body.String(); !strings.Contains(body, "rejected") {
		t.Errorf("decided view after the decisions:\n%s", body)
	}
}

// decideOne queues two picks and rejects the second, so one waits and one is decided.
// It returns the release titles of the pending and the decided pick.
func (e *env) decideOne() (pending, decided string) {
	e.t.Helper()
	ids := e.queue(2)
	e.post("/approvals/"+itoa(ids[1])+"/reject", url.Values{})
	return "Bocchi the Rock! - 03", "Bocchi the Rock! - 04"
}

func TestApprovalsViews(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	pending, decided := e.decideOne()
	waitingTab := `<a href="/approvals" aria-current="page">Waiting <span class="count">1</span></a>`
	for _, path := range []string{"/approvals", "/approvals?show=nonsense"} {
		body := mainOf(t, e.page("GET", path, nil, 200).Body.String())
		for _, w := range []string{`id="pending"`, pending, `class="subnav"`, waitingTab, `<a href="/approvals?show=decided">Decided</a>`} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q", path, w)
			}
		}
		for _, w := range []string{`id="decided"`, decided} {
			if strings.Contains(body, w) {
				t.Errorf("%s shows %q", path, w)
			}
		}
	}
	body := mainOf(t, e.page("GET", "/approvals?show=decided", nil, 200).Body.String())
	for _, w := range []string{`id="decided"`, decided, `<a href="/approvals?show=decided" aria-current="page">Decided</a>`,
		`<a href="/approvals">Waiting <span class="count">1</span></a>`, "The last 1 picks", "by you"} {
		if !strings.Contains(body, w) {
			t.Errorf("decided view lacks %q", w)
		}
	}
	for _, w := range []string{`id="pending"`, pending, `action="/approvals/`} {
		if strings.Contains(body, w) {
			t.Errorf("decided view shows %q", w)
		}
	}
}

func TestApprovalsEmptyStates(t *testing.T) {
	t.Parallel()
	const lead = `<div class="empty"><strong>Nothing is waiting.`
	const settings = `href="/settings/downloads#dry-run"`

	e := newEnv(t)
	e.approveMode()
	body := mainOf(t, e.page("GET", "/approvals", nil, 200).Body.String())
	if !strings.Contains(body, lead) || strings.Contains(body, "See what was decided") || strings.Contains(body, "<table") {
		t.Errorf("empty queue without decisions:\n%s", body)
	}
	if b := mainOf(t, e.page("GET", "/approvals?show=decided", nil, 200).Body.String()); !strings.Contains(b, "Nothing has been decided yet.") {
		t.Errorf("decided view without decisions:\n%s", b)
	}

	ids := e.queue(1)
	e.post("/approvals/"+itoa(ids[0])+"/reject", url.Values{})
	body = mainOf(t, e.page("GET", "/approvals", nil, 200).Body.String())
	if !strings.Contains(body, lead) || !strings.Contains(body, `href="/approvals?show=decided">See what was decided</a>`) ||
		strings.Contains(body, "<table") || strings.Contains(body, "Approve all") || strings.Contains(body, `id="pending"`) {
		t.Errorf("empty queue with a decision:\n%s", body)
	}
	if !strings.Contains(body, "In approve mode the picks of a run wait here.") {
		t.Error("the mode paragraph is gone")
	}

	for mode, text := range map[string]string{config.ModeDryRun: "Dry run is on", config.ModeAuto: "The mode is auto"} {
		e.cfg.Mode = mode
		body := mainOf(t, e.page("GET", "/approvals", nil, 200).Body.String())
		if !strings.Contains(body, lead) || !strings.Contains(body, settings) || strings.Count(body, text) != 1 {
			t.Errorf("empty queue in %s:\n%s", mode, body)
		}
	}
}

// A mode change is easy to undo, so it asks nothing.
func TestModeSwitchNeedsNoConfirmation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.cfg.Mode = config.ModeDryRun // the config file says dry run

	e.page("POST", "/settings/mode", url.Values{"mode": {"banana"}}, 400)

	loc := e.post("/settings/mode", url.Values{"mode": {"approve"}})
	if !strings.Contains(loc, "Approve+mode") {
		t.Errorf("redirect %q", loc)
	}
	eff := e.srv.effective(ctx)
	if eff.EffectiveMode() != config.ModeApprove || eff.DryRun() {
		t.Errorf("effective %q dry %v", eff.EffectiveMode(), eff.DryRun())
	}
	if body := e.page("GET", "/series", nil, 200).Body.String(); !strings.Contains(body, "Approve mode.") ||
		strings.Contains(body, "Dry run is on") {
		t.Error("banner does not say approve mode")
	}
	e.post("/settings/mode", url.Values{"mode": {"auto"}})
	if m := e.srv.effective(ctx).EffectiveMode(); m != config.ModeAuto {
		t.Errorf("mode %q", m)
	}
	e.post("/settings/mode", url.Values{"mode": {"approve"}})
	e.post("/settings/mode", url.Values{"mode": {"dry_run"}})
	if m := e.srv.effective(ctx).EffectiveMode(); m != config.ModeDryRun {
		t.Errorf("mode %q, want dry_run", m)
	}
}

// post sends a form without a session, as the ntfy app and a phone browser do.
func rawRequest(srv *Server, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(""))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestSignedLinks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	ids := e.queue(3)
	cfg := *e.cfg
	cfg.Auth.Mode = config.AuthPassword // links must work without a login; nothing else may
	cfg.BaseURL = "https://anime.lan"
	srv := New(Options{Config: &cfg, Store: e.st, Client: e.dl, Version: "test", Now: func() time.Time { return testNow }})
	t.Cleanup(srv.Wait)

	if rec := rawRequest(srv, "POST", "/api/approvals/approve-all"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("API without login: %d", rec.Code)
	}
	if rec := rawRequest(srv, "GET", "/approvals"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("page without login: %d", rec.Code)
	}

	ctx := context.Background()
	links := &approval.Links{Store: e.st, BaseURL: cfg.BaseURL, Now: func() time.Time { return testNow }}
	as, _ := e.st.ListApprovals(ctx, 0, store.ApprovalPending)
	yes, no, err := links.ForEntries(ctx, as[:2])
	if err != nil {
		t.Fatal(err)
	}
	path := func(u string) string { return strings.TrimPrefix(u, cfg.BaseURL) }

	// Opening the link changes nothing: it only asks for a click.
	rec := rawRequest(srv, "GET", path(yes))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Approve 2") || len(e.dl.adds) != 0 {
		t.Fatalf("GET link: %d, adds %d\n%s", rec.Code, len(e.dl.adds), rec.Body.String())
	}
	rec = rawRequest(srv, "POST", path(yes))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Approved 2.") || len(e.dl.adds) != 2 {
		t.Fatalf("POST link: %d, adds %d\n%s", rec.Code, len(e.dl.adds), rec.Body.String())
	}
	// One-time: a replay finds nothing pending, and neither does the reject link of the same entries.
	for _, u := range []string{yes, no} {
		rec = rawRequest(srv, "POST", path(u))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Nothing to do") || len(e.dl.adds) != 2 {
			t.Fatalf("replay: %d, adds %d\n%s", rec.Code, len(e.dl.adds), rec.Body.String())
		}
	}
	// The third entry was not in the link and is still pending.
	if pend, _ := e.st.ListApprovals(ctx, 0, store.ApprovalPending); len(pend) != 1 || pend[0].ID != ids[2] {
		t.Errorf("pending %+v", pend)
	}
	// Forged and expired links are refused.
	if rec = rawRequest(srv, "POST", path(yes)+"x"); rec.Code != http.StatusBadRequest {
		t.Errorf("forged link: %d", rec.Code)
	}
	soon, _, _ := links.ForEntries(ctx, as[2:])
	srv.now = func() time.Time { return testNow.Add(48 * time.Hour) }
	if rec = rawRequest(srv, "POST", path(soon)); rec.Code != http.StatusBadRequest || len(e.dl.adds) != 2 {
		t.Errorf("expired link: %d, adds %d", rec.Code, len(e.dl.adds))
	}
}

func TestApprovalsDryRunNotice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.queue(1)
	e.cfg.Mode = config.ModeDryRun
	body := e.page("GET", "/approvals", nil, 200).Body.String()
	if !strings.Contains(body, "you can reject these picks") || strings.Contains(body, "nothing can be approved") {
		t.Errorf("dry-run notice with a waiting pick:\n%s", body)
	}
	if !strings.Contains(body, `<a href="/settings/downloads#dry-run">Choose approve mode</a>`) || strings.Contains(body, "/settings#mode") {
		t.Error("the mode link is wrong")
	}
	if !strings.Contains(body, "1 queued pick") || strings.Contains(body, "1 queued picks") {
		t.Error("plural of one pick")
	}
	dash := e.page("GET", "/", nil, 200).Body.String()
	if strings.Contains(dash, `class="btn primary" href="/approvals"`) || !strings.Contains(dash, `class="btn" href="/approvals"`) {
		t.Error("the dashboard link is primary in dry run")
	}
}

func TestApprovalsOneMainButton(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	e.queue(3)
	body := e.page("GET", "/approvals", nil, 200).Body.String()
	_, main, _ := strings.Cut(body, "<main")
	if n := strings.Count(main, `class="primary"`); n != 1 || !strings.Contains(main, ">Approve all 3</button>") {
		t.Errorf("primary buttons: %d", n)
	}
	if n := strings.Count(main, `<div class="actions">`); n != 4 { // bulk row plus one per pick
		t.Errorf("actions cells: %d", n)
	}
	if !strings.Contains(e.page("GET", "/", nil, 200).Body.String(), `class="btn primary" href="/approvals"`) {
		t.Error("the dashboard link is not primary in approve mode")
	}
}

// seedDownload stores a download of Bocchi episodes 1-12 with a release title.
func (e *env) seedDownload(hash, title string, state store.DownloadState, errText string, progress float64) {
	e.t.Helper()
	ctx := context.Background()
	sid, from, to := int64(130003), 1, 12
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: hash, Source: "nyaa", Title: title}, testNow); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: hash, SeriesID: &sid, EpFrom: &from, EpTo: &to,
		State: state, Error: errText, Progress: progress, AddedAt: testNow.Add(-time.Hour)}); err != nil {
		e.t.Fatal(err)
	}
}

func TestApprovalReplacesDeadDownloads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	h := func(c string) string { return strings.Repeat(c, 40) }
	e.seedDownload(h("1"), "Old A", store.DownloadRemoved, store.VanishedError, 0)
	e.seedDownload(h("2"), "Done B", store.DownloadCompleted, "", 1)
	e.seedDownload(h("3"), "Old C", store.DownloadFailed, "disk full", 0.2)
	e.queue(1)

	var list []api.ApprovalView
	e.do("GET", "/api/approvals", nil, 200, &list)
	got := list[0].Replaces
	if len(got) != 2 || got[0].Title != "Old C" || got[0].Why != "failed: disk full" ||
		got[1].Title != "Old A" || got[1].Why != "no longer in the client" {
		t.Fatalf("replaces %+v", got)
	}
	body := mainOf(t, e.page("GET", "/approvals", nil, 200).Body.String())
	for _, w := range []string{"replaces Old C (failed: disk full)", "replaces Old A (no longer in the client)"} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Contains(body, "Done B") {
		t.Error("page names the completed download")
	}
}

func TestApprovalWithoutEarlierDownloadsReplacesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	e.queue(1)
	var list []api.ApprovalView
	e.do("GET", "/api/approvals", nil, 200, &list)
	if len(list[0].Replaces) != 0 {
		t.Fatalf("replaces %+v", list[0].Replaces)
	}
	if body := mainOf(t, e.page("GET", "/approvals", nil, 200).Body.String()); strings.Contains(body, "replaces") {
		t.Error("page shows replaces")
	}
}
