// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func stateOf(t *testing.T, e *env, series int64, ep int) store.EpisodeRecord {
	t.Helper()
	recs, err := ledger.Load(context.Background(), e.st, series)
	if err != nil {
		t.Fatal(err)
	}
	return recs[series][ep]
}

func addOVA(t *testing.T, e *env) {
	t.Helper()
	err := e.st.UpsertSeries(context.Background(), store.Series{ID: 777, TitleRomaji: "Bocchi OVA", Format: "OVA",
		AiringStatus: "FINISHED", Episodes: ptr(2), ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSkipAndBlockEpisodesAndRanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d api.SeriesDetail
	e.do("POST", "/api/series/130003/skip", `{"range":"4-5, 8","reason":"recap"}`, 200, &d)
	for _, ep := range []int{4, 5, 8} {
		if r := stateOf(t, e, 130003, ep); r.State != ledger.Skipped || r.Actor != ledger.ActorUser || r.Reason != "recap" {
			t.Errorf("episode %d: %+v", ep, r)
		}
	}
	if d.Grid[3].State != epSkipped || d.Grid[3].Gate != "ledger" || !strings.Contains(d.Grid[3].Reason, "skipped by you (recap)") {
		t.Errorf("grid %+v", d.Grid[3])
	}
	if d.WantedCount != 7 { // 12 episodes, 2 on disk, 3 skipped
		t.Errorf("wanted %d: %s", d.WantedCount, d.WantedRanges)
	}
	if len(d.Held) != 1 || d.Held[0].Ranges != "4-5, 8" || !strings.Contains(d.Held[0].Reason, "recap") {
		t.Errorf("held %+v", d.Held)
	}
	e.do("POST", "/api/series/130003/block", `{"episodes":[5,9]}`, 200, &d)
	if d.Grid[4].State != epBlocked || d.Grid[8].State != epBlocked || d.Grid[3].State != epSkipped {
		t.Errorf("grid %+v", d.Grid)
	}
	if r := stateOf(t, e, 130003, 5); r.State != ledger.Blocked || r.Reason != "blocked in the web UI" {
		t.Errorf("%+v", r)
	}
	// The same action again is a no-op; bad input is refused without changing anything.
	e.do("POST", "/api/series/130003/block", `{"episodes":[5]}`, 200, nil)
	e.errorOf("POST", "/api/series/130003/skip", `{}`, 400)
	e.errorOf("POST", "/api/series/130003/skip", `{"range":"x"}`, 400)
	e.errorOf("POST", "/api/series/130003/skip", `{"range":"5-3"}`, 400)
	e.errorOf("POST", "/api/series/130003/skip", `{"range":"1-99999"}`, 400)
	e.errorOf("POST", "/api/series/130003/skip", `{"episodes":[3],"all":true,"confirm":true}`, 400)
	e.errorOf("POST", "/api/series/999/skip", `{"episodes":[3]}`, 404)
	// Download again undoes both.
	e.do("POST", "/api/series/130003/redownload", `{"range":"4-5"}`, 200, &d)
	if d.Grid[3].State != epWanted || d.Grid[4].State != epWanted || d.Grid[8].State != epBlocked {
		t.Errorf("grid %+v", d.Grid)
	}
}

func TestWholeSeriesNeedsConfirmation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d api.SeriesDetail
	// Bocchi is finished and has 12 episodes; 1 and 2 are on disk and stay.
	body := e.errorOf("POST", "/api/series/130003/block", `{"all":true}`, 400)
	if !strings.Contains(body, "confirmation required") || !strings.Contains(body, "10 episodes") {
		t.Errorf("error %q", body)
	}
	if r := stateOf(t, e, 130003, 3); r.State != "" {
		t.Errorf("nothing may change without a confirmation: %+v", r)
	}
	e.do("POST", "/api/series/130003/block", `{"all":true,"confirm":true,"reason":"never"}`, 200, &d)
	if d.WantedCount != 0 || !d.Monitored {
		t.Errorf("wanted %d monitored %v", d.WantedCount, d.Monitored)
	}
	if r := stateOf(t, e, 130003, 12); r.State != ledger.Blocked || r.Reason != "never" {
		t.Errorf("%+v", r)
	}
	if r := stateOf(t, e, 130003, 1); r.State == ledger.Blocked {
		t.Errorf("an episode on disk is blocked: %+v", r)
	}
	// The inverse takes everything back, and only that.
	e.errorOf("POST", "/api/series/130003/redownload", `{"all":true}`, 400)
	e.do("POST", "/api/series/130003/redownload", `{"all":true,"confirm":true}`, 200, &d)
	if d.WantedCount != 10 {
		t.Errorf("wanted %d", d.WantedCount)
	}

	// A series that is still airing is no longer monitored, so later episodes stay out too;
	// "download again" monitors it again.
	e.do("POST", "/api/series/154587/skip", `{"all":true,"confirm":true}`, 200, &d)
	if d.Monitored {
		t.Error("an airing series stays monitored")
	}
	e.do("POST", "/api/series/154587/redownload", `{"all":true,"confirm":true}`, 200, &d)
	if !d.Monitored {
		t.Error("download again does not monitor the series")
	}
}

func TestBulkSeasonsAndSpecials(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addOVA(t, e)
	e.errorOf("POST", "/api/ignore/nuke", `{"series_ids":[777],"confirm":true}`, 400)
	e.errorOf("POST", "/api/ignore/skip", `{}`, 400)
	e.errorOf("POST", "/api/ignore/skip", `{"formats":["nope"]}`, 400)
	e.errorOf("POST", "/api/ignore/skip", `{"series_ids":[5]}`, 404)
	if body := e.errorOf("POST", "/api/ignore/skip", `{"specials":true}`, 400); !strings.Contains(body, "confirmation required") {
		t.Errorf("error %q", body)
	}
	var res api.BulkResult
	e.do("POST", "/api/ignore/skip", `{"specials":true,"confirm":true,"reason":"no specials"}`, 200, &res)
	if res.Changed != 2 || len(res.Series) != 1 || res.Series[0].SeriesID != 777 || res.Series[0].Ranges != "1-2" {
		t.Errorf("%+v", res)
	}
	if r := stateOf(t, e, 777, 2); r.State != ledger.Skipped {
		t.Errorf("%+v", r)
	}
	if r := stateOf(t, e, 130003, 3); r.State != "" {
		t.Errorf("a TV series changed: %+v", r)
	}
	// Two seasons at once, by id; the specials are blocked on top of their skip.
	e.do("POST", "/api/ignore/block", `{"series_ids":[130003,777],"confirm":true}`, 200, &res)
	if res.Changed != 12 || len(res.Series) != 2 {
		t.Errorf("%+v", res)
	}
	e.do("POST", "/api/ignore/redownload", `{"formats":["ova"],"confirm":true}`, 200, &res)
	if res.Changed != 2 || stateOf(t, e, 777, 1).State != ledger.Wanted {
		t.Errorf("%+v", res)
	}
}

func TestIgnoreInTheUI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	addOVA(t, e)
	body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	for _, want := range []string{`action="/series/130003/ignore"`, `value="block"`, "Download again", "whole season"} {
		if !strings.Contains(body, want) {
			t.Errorf("series page lacks %q", want)
		}
	}
	list := e.page("GET", "/series?status=all&view=table", nil, 200).Body.String()
	for _, want := range []string{`action="/ignore"`, `name="series" value="777"`, `name="specials"`} {
		if !strings.Contains(list, want) {
			t.Errorf("series list lacks %q", want)
		}
	}
	// Episodes apply at once.
	rec := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"6-7"}, "reason": {"filler"}}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=2+episodes+skipped") {
		t.Errorf("redirect %q", loc)
	}
	body = e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, "skipped (user: filler)") {
		t.Error("the reason is not shown")
	}
	// A bad range shows the form again with the error (ui_formerrs_test.go).
	e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"zz"}}, http.StatusOK)
	// The whole season asks first and changes nothing until it is confirmed.
	rec = e.page("POST", "/series/130003/ignore", url.Values{"action": {"block"}, "scope": {"all"}}, http.StatusOK)
	page := rec.Body.String()
	if !strings.Contains(page, "Block</strong> 9 episodes") || !strings.Contains(page, `name="confirm" value="yes"`) {
		t.Errorf("confirmation page: %s", page)
	}
	if r := stateOf(t, e, 130003, 9); r.State != "" {
		t.Errorf("changed before the confirmation: %+v", r)
	}
	e.page("POST", "/series/130003/ignore", url.Values{"action": {"block"}, "scope": {"all"}, "confirm": {"yes"}}, http.StatusSeeOther)
	if r := stateOf(t, e, 130003, 9); r.State != ledger.Blocked {
		t.Errorf("%+v", r)
	}
	// Bulk: nothing selected, then the specials with a confirmation.
	e.page("POST", "/ignore", url.Values{"action": {"skip"}}, http.StatusOK)
	rec = e.page("POST", "/ignore", url.Values{"action": {"skip"}, "specials": {"1"}}, http.StatusOK)
	if page := rec.Body.String(); !strings.Contains(page, "Bocchi OVA") || !strings.Contains(page, `name="specials" value="1"`) {
		t.Errorf("bulk confirmation: %s", page)
	}
	if r := stateOf(t, e, 777, 1); r.State != "" {
		t.Errorf("changed before the confirmation: %+v", r)
	}
	e.page("POST", "/ignore", url.Values{"action": {"skip"}, "specials": {"1"}, "confirm": {"yes"}}, http.StatusSeeOther)
	if r := stateOf(t, e, 777, 1); r.State != ledger.Skipped {
		t.Errorf("%+v", r)
	}
}

// The ledger gate cannot be turned off: a patch that tries is refused, and skip and block still work.
func TestLedgerGateCannotBeTurnedOff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PUT", "/api/gates", `{"ledger":{"enabled":false}}`, 400, nil)
	e.do("POST", "/api/series/130003/skip", `{"episodes":[3]}`, 200, nil)
	e.do("POST", "/api/series/130003/block", `{"episodes":[4]}`, 200, nil)
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Grid[2].State != epSkipped || d.Grid[3].State != epBlocked {
		t.Errorf("grid %+v", d.Grid[2:4])
	}
}

// Rejected picks are skipped and removed episodes are acquired_removed; blocking replaces
// either, and download again brings them back.
func TestSkipOverRemovedAndRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	removeEpisode(t, e, 5)
	if _, err := ledger.Skip(context.Background(), e.st, 130003, []int{6}, "rejected in the approval queue", testNow); err != nil {
		t.Fatal(err)
	}
	var d api.SeriesDetail
	e.do("POST", "/api/series/130003/block", `{"episodes":[5,6]}`, 200, &d)
	if len(d.Removed) != 0 || d.Grid[4].State != epBlocked || d.Grid[5].State != epBlocked {
		t.Errorf("removed %v grid %+v", d.Removed, d.Grid[4:6])
	}
	hist, _ := e.st.ListEpisodeHistory(context.Background(), 130003, 5, 10)
	if len(hist) != 2 || hist[0].To != ledger.AcquiredRemoved || hist[1].To != ledger.Blocked {
		t.Errorf("history %+v", hist)
	}
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[5,6]}`, 200, &d)
	if d.Grid[4].State != epWanted || d.Grid[5].State != epWanted {
		t.Errorf("grid %+v", d.Grid[4:6])
	}
}

// Download again undoes a reject or a skip to plain missing; on any other episode it is an
// explicit request, marked in the grid, and refused on a series set to "Nothing".
func TestRedownloadUndoesRejectAndMarksRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := ledger.Set(ctx, e.st, 130003, []int{5, 6}, ledger.Skipped, "approval", "rejected in the approval queue", testNow); err != nil {
		t.Fatal(err)
	}
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[5,6,8]}`, 200, nil)
	for _, ep := range []int{5, 6} {
		if v := e.gridEp(130003, ep); v.State != epWanted || v.Requested {
			t.Errorf("undone reject %d: %+v, want plain missing", ep, v)
		}
		if r := stateOf(t, e, 130003, ep); r.Actor != ledger.ActorUndo {
			t.Errorf("undone reject %d: %+v", ep, r)
		}
	}
	if v := e.gridEp(130003, 8); v.State != epWanted || !v.Requested {
		t.Errorf("requested 8: %+v", v)
	}
	if v := e.gridEp(130003, 7); v.Requested {
		t.Errorf("untouched 7: %+v", v)
	}
	main := mainOf(t, e.page("GET", "/series/130003", nil, 200).Body.String())
	if !strings.Contains(main, "Episode 8: missing, requested by you") || strings.Contains(main, "Episode 5: missing, requested") ||
		!strings.Contains(main, "1 of the missing requested by you") {
		t.Errorf("the grid does not mark the request: %s", main)
	}
	// Download again of the now plain missing episode 5 requests it.
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[5]}`, 200, nil)
	if v := e.gridEp(130003, 5); v.State != epWanted || !v.Requested {
		t.Errorf("second download again of 5: %+v, want requested", v)
	}
	if r := stateOf(t, e, 130003, 5); r.Actor != ledger.ActorUser {
		t.Errorf("second download again of 5: %+v", r)
	}
	if hist, _ := e.st.ListEpisodeHistory(ctx, 130003, 5, 10); len(hist) != 3 || hist[2].From != ledger.Wanted || hist[2].To != ledger.Wanted {
		t.Errorf("history of 5: %+v", hist)
	}

	// "Nothing" wins over the request; download again of a missing episode says so.
	e.do("PATCH", "/api/series/130003", map[string]any{"download": "nothing"}, 200, nil)
	if got := e.wantedEps(130003); len(got) != 0 {
		t.Errorf("nothing: wanted %v", got)
	}
	if msg := e.errorOf("POST", "/api/series/130003/redownload", `{"episodes":[9]}`, http.StatusConflict); !strings.Contains(msg, "set to download nothing") {
		t.Errorf("api error %q", msg)
	}
	body := mainOf(t, e.page("POST", "/series/130003/ignore", url.Values{"action": {"redownload"}, "episodes": {"9"}}, http.StatusOK).Body.String())
	if !strings.Contains(body, "set to download nothing") || !strings.Contains(body, `href="/series/130003#download"`) {
		t.Errorf("form error: %s", body)
	}
	if r := stateOf(t, e, 130003, 9); r.State != "" {
		t.Errorf("refused but changed: %+v", r)
	}
	// Undoing a skip only returns the episode to plain missing: allowed.
	e.do("POST", "/api/series/130003/skip", `{"episodes":[10]}`, 200, nil)
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[10]}`, 200, nil)
	if r := stateOf(t, e, 130003, 10); r.State != ledger.Wanted || r.Actor != ledger.ActorUndo {
		t.Errorf("undone skip: %+v", r)
	}
}

// Bulk download again leaves a series set to "Nothing" out of the request instead of
// refusing the whole selection; its skips are still undone.
func TestBulkRedownloadPassesOverNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("POST", "/api/series/130003/block", `{"episodes":[11]}`, 200, nil)
	e.do("POST", "/api/series/130003/skip", `{"episodes":[12]}`, 200, nil)
	e.do("POST", "/api/series/154587/block", `{"episodes":[20]}`, 200, nil)
	e.do("PATCH", "/api/series/130003", map[string]any{"download": "nothing"}, 200, nil)
	var res api.BulkResult
	e.do("POST", "/api/ignore/redownload", `{"series_ids":[130003,154587],"confirm":true}`, 200, &res)
	if r := stateOf(t, e, 154587, 20); r.State != ledger.Wanted || r.Actor != ledger.ActorUser {
		t.Errorf("Frieren 20: %+v", r)
	}
	if r := stateOf(t, e, 130003, 11); r.State != ledger.Blocked {
		t.Errorf("Bocchi 11 on a series set to Nothing: %+v", r)
	}
	if r := stateOf(t, e, 130003, 12); r.State != ledger.Wanted || r.Actor != ledger.ActorUndo {
		t.Errorf("Bocchi 12 skip not undone: %+v", r)
	}
	if res.Changed != 2 || len(res.Series) != 2 || !strings.Contains(strings.Join(res.Series[0].Notes, " "), "episodes 11 stay as they are") {
		t.Errorf("%+v", res)
	}
}

func TestIgnoreRoutesNeedACSRFToken(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	form := func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }
	body := "action=skip&specials=1&confirm=yes"
	a.want(a.do("POST", "/ignore", body, cookie(c), form), 403)
	a.want(a.do("POST", "/ignore", body+"&csrf_token=wrong", cookie(c), form), 403)
	a.want(a.do("POST", "/series/1/ignore", "action=skip&episodes=1", cookie(c), form), 403)
	a.want(a.do("POST", "/api/ignore/skip", `{"specials":true,"confirm":true}`, cookie(c)), 403)
	a.want(a.do("POST", "/api/series/1/skip", `{"episodes":[1]}`, cookie(c), header(csrfHeader, "wrong")), 403)
	// With the token the request is processed (and refused for what it asks).
	a.want(a.do("POST", "/api/ignore/skip", `{"specials":true,"confirm":true}`, cookie(c), header(csrfHeader, csrf)), 400)
}
