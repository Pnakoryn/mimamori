// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// removeEpisode records episode ep of Bocchi as deleted by the user.
func removeEpisode(t *testing.T, e *env, ep int) {
	t.Helper()
	err := e.st.ApplyEpisodeTransitions(context.Background(), []store.EpisodeTransition{{SeriesID: 130003, Episode: ep,
		To: ledger.AcquiredRemoved, Actor: ledger.ActorLibrary, Reason: ledger.ReasonRemovedByUser,
		LocalPath: "Bocchi/5.mkv", At: testNow}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRemovedEpisodesAndDownloadAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	removeEpisode(t, e, 5)
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Grid[4].State != epRemoved || d.Grid[3].State != epWanted || d.WantedCount != 9 {
		t.Errorf("grid %+v wanted %d", d.Grid[2:6], d.WantedCount)
	}
	if len(d.Removed) != 1 || d.Removed[0].Episode != 5 || d.Removed[0].Reason != ledger.ReasonRemovedByUser ||
		d.Removed[0].Path != "Bocchi/5.mkv" {
		t.Errorf("removed %+v", d.Removed)
	}

	e.errorOf("POST", "/api/series/130003/redownload", `{"episodes":[]}`, 400)
	e.errorOf("POST", "/api/series/130003/redownload", `{"episodes":[0]}`, 400)
	e.errorOf("POST", "/api/series/999/redownload", `{"episodes":[5]}`, 404)
	e.do("POST", "/api/series/130003/redownload", `{"episodes":[5]}`, 200, &d)
	if d.Grid[4].State != epWanted || d.WantedCount != 10 || len(d.Removed) != 0 {
		t.Errorf("after download again: %+v wanted %d removed %v", d.Grid[4], d.WantedCount, d.Removed)
	}
	hist, err := e.st.ListEpisodeHistory(context.Background(), 130003, 5, 10)
	if err != nil || len(hist) != 2 || hist[1].To != ledger.Wanted || hist[1].Actor != ledger.ActorUser {
		t.Errorf("history %+v, %v", hist, err)
	}
}

func TestRemovedEpisodesInTheUI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	removeEpisode(t, e, 5)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	for _, want := range []string{`class="ep removed`, "Removed from the library", "Download again", `action="/series/130003/redownload"`} {
		if !strings.Contains(body, want) {
			t.Errorf("series page lacks %q", want)
		}
	}
	rec := e.page("POST", "/series/130003/redownload", url.Values{"episode": {"5"}}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=") {
		t.Errorf("redirect %q", loc)
	}
	rec = e.page("POST", "/series/130003/redownload", url.Values{"episode": {"x"}}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "err=") {
		t.Errorf("redirect %q", loc)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Grid[4].State != epWanted {
		t.Errorf("episode 5 is %s", d.Grid[4].State)
	}
}

func TestLibraryProblemsAndConfirmation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	ps := []library.Problem{{Kind: library.ProblemMass, SeriesID: 130003, Message: "7 of 12 files vanished at once", At: testNow}}
	b, _ := json.Marshal(ps)
	if err := e.st.CacheSet(context.Background(), "library:problems", b, 0); err != nil {
		t.Fatal(err)
	}
	var got []library.Problem
	e.do("GET", "/api/library/problems", nil, 200, &got)
	if len(got) != 1 || got[0].SeriesID != 130003 {
		t.Fatalf("problems %+v", got)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if len(d.LibraryProblems) != 1 || !strings.Contains(d.LibraryProblems[0], "7 of 12") {
		t.Errorf("series problems %v", d.LibraryProblems)
	}
	if !strings.Contains(e.page("GET", "/series/130003", nil, 200).Body.String(), "Yes, I deleted them") {
		t.Error("confirm button missing")
	}
	e.do("POST", "/api/series/130003/confirm-removal", nil, 202, nil)
	if v, err := e.st.CacheGet(context.Background(), "library:confirm:130003"); err != nil || string(v) != "1" {
		t.Errorf("confirmation %q, %v", v, err)
	}
	e.errorOf("POST", "/api/series/999/confirm-removal", nil, 404)
}

// Archived episodes (the series folder moved on purpose) are not in the removed list.
func TestRemovedExcludesArchived(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	removeEpisode(t, e, 5)
	err := e.st.ApplyEpisodeTransitions(context.Background(), []store.EpisodeTransition{{SeriesID: 130003, Episode: 6,
		To: ledger.AcquiredRemoved, Actor: ledger.ActorLibrary, Reason: ledger.ReasonArchived,
		LocalPath: "Bocchi/6.mkv", At: testNow}})
	if err != nil {
		t.Fatal(err)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if len(d.Removed) != 1 || d.Removed[0].Episode != 5 {
		t.Errorf("removed %+v", d.Removed)
	}
}
