// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func TestFetchableEpisodes(t *testing.T) {
	t.Parallel()
	grid := []api.EpisodeView{{Episode: 1, Why: "list_progress"}, {Episode: 2, Why: "skipped"}, {Episode: 3, Why: "blocked"},
		{Episode: 4, Why: "acquired_removed"}, {Episode: 5, Why: "local"}, {Episode: 6, Why: "unavailable"},
		{Episode: 7, Why: api.WhyNotAired}, {Episode: 8, Why: api.WhyCountUnknown}}
	if wholeSeriesMode(grid, nil) {
		t.Error("whole mode with an episode on disk")
	}
	if got := fetchableEpisodes(grid, false); len(got) != 2 || got[0] != 1 || got[1] != 6 {
		t.Errorf("missing %v", got)
	}
	if got := fetchableEpisodes(grid, true); len(got) != 6 {
		t.Errorf("whole %v", got)
	}
}

func ledgerStates(t *testing.T, e *env) map[int]store.EpisodeRecord {
	t.Helper()
	recs, err := ledger.Load(context.Background(), e.st, 130003)
	if err != nil {
		t.Fatal(err)
	}
	return recs[130003]
}

func postFetch(e *env, id string, form url.Values) string {
	return e.page("POST", "/series/"+id+"/fetch-missing", form, 303).Header().Get("Location")
}

func TestFetchMissingMode(t *testing.T) {
	t.Parallel()
	e := holeEnv(t)
	ctx := context.Background()
	for _, ep := range []int{5, 6, 7} {
		if err := e.st.DeleteLocalFile(ctx, "Bocchi/e"+string(rune('a'+ep))+".mkv"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ledger.Skip(ctx, e.st, 130003, []int{5}, "", testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Block(ctx, e.st, 130003, []int{6}, "", testNow); err != nil {
		t.Fatal(err)
	}
	removeEpisode(t, e, 7)
	before := ledgerStates(t, e)

	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); !strings.Contains(body, "Download the missing episodes") {
		t.Errorf("no button: %s", body)
	}
	loc, _ := url.QueryUnescape(postFetch(e, "130003", url.Values{"episode": {"9"}}))
	if !strings.Contains(loc, "1-4") || !strings.Contains(loc, "Confirm to continue") || strings.Contains(loc, "monitoring") {
		t.Errorf("unconfirmed: %q", loc)
	}
	if got := ledgerStates(t, e); len(got) != len(before) {
		t.Errorf("unconfirmed changed the ledger: %v", got)
	}
	e.srv.Wait()
	if n := len(e.run.runs()); n != 0 {
		t.Fatalf("%d runs without confirm", n)
	}

	loc, _ = url.QueryUnescape(postFetch(e, "130003", url.Values{"confirm": {"1"}, "episode": {"9"}}))
	if !strings.Contains(loc, "Episodes 1-4 requested; searching now.") {
		t.Errorf("confirmed: %q", loc)
	}
	e.srv.Wait()
	got := ledgerStates(t, e)
	for ep := 1; ep <= 4; ep++ {
		if r := got[ep]; r.State != store.EpisodeWanted || r.Actor != ledger.ActorUser {
			t.Errorf("episode %d: %+v", ep, r)
		}
	}
	for ep, st := range map[int]store.EpisodeState{5: store.EpisodeSkipped, 6: store.EpisodeBlocked, 7: store.EpisodeAcquiredRemoved} {
		if got[ep].State != st {
			t.Errorf("episode %d: %s, want %s", ep, got[ep].State, st)
		}
	}
	if _, ok := got[9]; ok && got[9].State == store.EpisodeWanted {
		t.Error("posted episode 9 was requested")
	}
	runs := e.run.runs()
	if len(runs) != 1 || runs[0].Kind != orchestrator.KindSeries || len(runs[0].SeriesIDs) != 1 || runs[0].SeriesIDs[0] != 130003 {
		t.Errorf("runs %+v", runs)
	}
}

func TestFetchWholeMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	for _, p := range []string{"Bocchi/1.mkv", "Bocchi/2.mkv"} {
		if err := e.st.DeleteLocalFile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	sr, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.AiringStatus = "FINISHED"
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetSeriesMonitored(ctx, 130003, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Skip(ctx, e.st, 130003, []int{3, 4, 5}, "", testNow); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); !strings.Contains(body, "Download the whole series") {
		t.Errorf("no whole-series button: %s", body)
	}
	loc, _ := url.QueryUnescape(postFetch(e, "130003", url.Values{}))
	if !strings.Contains(loc, "1-12") || !strings.Contains(loc, "starts monitoring the series") {
		t.Errorf("unconfirmed: %q", loc)
	}
	e.run.busy = true
	loc, _ = url.QueryUnescape(postFetch(e, "130003", url.Values{"confirm": {"1"}}))
	if !strings.Contains(loc, "Episodes 1-12 requested; the search starts with the next run.") {
		t.Errorf("busy: %q", loc)
	}
	e.run.busy = false
	got := ledgerStates(t, e)
	for ep := 1; ep <= 12; ep++ {
		if !ledger.IsRequest(got[ep]) { // whole means whole: the skips too
			t.Errorf("episode %d not requested: %+v", ep, got[ep])
		}
	}
	if sr, _ := e.st.GetSeries(ctx, 130003); !sr.Monitored {
		t.Error("series not monitored")
	}
	loc, _ = url.QueryUnescape(postFetch(e, "130003", url.Values{"confirm": {"1"}}))
	e.srv.Wait()
	if runs := e.run.runs(); len(runs) != 1 || runs[0].Kind != orchestrator.KindSeries {
		t.Errorf("runs %+v (%s)", runs, loc)
	}
}

// A series set to "Nothing" gets no fetch button, and a stale post neither requests nor
// turns monitoring on.
func TestFetchRefusedOnNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	for _, p := range []string{"Bocchi/1.mkv", "Bocchi/2.mkv"} {
		if err := e.st.DeleteLocalFile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.SetSeriesMonitored(ctx, 130003, false); err != nil {
		t.Fatal(err)
	}
	e.do("PATCH", "/api/series/130003", map[string]any{"download": "nothing"}, 200, nil)
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(body, "fetch-missing") {
		t.Error("fetch button on a series set to Nothing")
	}
	loc, _ := url.QueryUnescape(postFetch(e, "130003", url.Values{"confirm": {"1"}}))
	if !strings.Contains(loc, "set to download nothing") {
		t.Errorf("redirect %q", loc)
	}
	if sr, _ := e.st.GetSeries(ctx, 130003); sr.Monitored {
		t.Error("refused fetch turned monitoring on")
	}
	for ep, r := range ledgerStates(t, e) {
		if r.State == store.EpisodeWanted {
			t.Errorf("episode %d wanted: %+v", ep, r)
		}
	}
}

func TestFetchButtonAbsent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(body, "fetch-missing") {
		t.Error("button with nothing fetchable")
	}
}

func TestFetchUnmonitoredWithFilesIsNotWholeMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t) // Bocchi has 1.mkv and 2.mkv on disk
	if err := e.st.SetSeriesMonitored(context.Background(), 130003, false); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(body, "Download the whole series") {
		t.Errorf("whole-series button for a series with files: %s", body)
	}
	loc, _ := url.QueryUnescape(postFetch(e, "130003", url.Values{"confirm": {"1"}}))
	if strings.Contains(loc, "requested") {
		t.Errorf("requested: %q", loc)
	}
	for ep, r := range ledgerStates(t, e) {
		if r.State == store.EpisodeWanted && r.Actor == ledger.ActorUser {
			t.Errorf("episode %d requested by the button", ep)
		}
	}
}
