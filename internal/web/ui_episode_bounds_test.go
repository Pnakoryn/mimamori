// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Skip, block and "download again" refuse an episode beyond the series' episode count, in the
// form and over the API; a series of unknown length accepts any number.
func TestEpisodeBeyondTheSeriesIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	// Bocchi has 12 episodes.
	if msg := e.errorOf("POST", "/api/series/130003/skip", `{"episodes":[99]}`, 400); !strings.Contains(msg, "episode 99 does not exist") {
		t.Errorf("API refusal %q", msg)
	}
	e.errorOf("POST", "/api/series/130003/block", `{"range":"10-99"}`, 400)
	body := e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"99"}}, http.StatusOK).Body.String()
	if !strings.Contains(body, `id="err-episodes"`) || !strings.Contains(body, "episode 99 does not exist") {
		t.Errorf("form shows no field error:\n%s", mainOf(t, body))
	}
	if r := stateOf(t, e, 130003, 99); r.State != "" {
		t.Errorf("episode 99 was changed: %+v", r)
	}
	// Episode 12 is the last one and is fine.
	e.do("POST", "/api/series/130003/skip", `{"episodes":[12]}`, 200, nil)

	// The length is unknown (0): accepted.
	if err := e.st.UpsertSeries(ctx, store.Series{ID: 777, TitleRomaji: "Open Ended", Format: "TV", AiringStatus: "RELEASING",
		ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	e.do("POST", "/api/series/777/skip", `{"episodes":[99]}`, 200, nil)
}

// A series with a romaji and an English title has one title: the search page's crumb shows
// the one of the series page. The plan rows take the planner's title, which is the
// same (planner.TestSeriesTitleIsTheDisplayTitle).
func TestOneTitlePerSeries(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	ctx := context.Background()
	sr, err := m.st.GetSeries(ctx, 154587)
	if err != nil {
		t.Fatal(err)
	}
	sr.TitleEnglish = "Frieren: Beyond Journey's End"
	if err := m.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	if main := mainOf(t, m.page("GET", "/series/154587", nil, 200).Body.String()); !strings.Contains(main, "<h1>Sousou no Frieren") {
		t.Errorf("series page heading:\n%s", main)
	}
	// The crumb of the search page; the English title still appears as a query sent.
	m.page("POST", "/series/154587/search", url.Values{}, http.StatusSeeOther)
	body := m.page("GET", "/series/154587/search", nil, 200).Body.String()
	if !strings.Contains(body, `<a href="/series/154587">`) || !strings.Contains(body, `Sousou no Frieren</a></p>`) ||
		strings.Contains(body, `Beyond Journey&#39;s End</a></p>`) {
		t.Errorf("search crumb:\n%s", mainOf(t, body))
	}
}

// An unknown series or page says so in words, not with the store's error.
func TestNotFoundPagesSayWhatIsMissing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series/999999", nil, http.StatusNotFound).Body.String()
	if strings.Contains(body, "store:") || !strings.Contains(body, "Series not found.") {
		t.Errorf("unknown series:\n%s", mainOf(t, body))
	}
}

// Without a preview, /plan does not speak of "the picks above"; with one it does.
func TestPlanRunSentenceNeedsAPreview(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Mode = config.ModeAuto
	if body := e.page("GET", "/plan", nil, 200).Body.String(); strings.Contains(body, "the picks above") {
		t.Error("/plan without a preview mentions the picks above")
	}
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, Plan: &planner.Plan{Budget: 20,
		Picks: []planner.Pick{{SeriesID: 130003, SeriesTitle: "Bocchi the Rock!", Episodes: []int{3}}}}}
	e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
	e.srv.Wait()
	if body := e.page("GET", "/plan", nil, 200).Body.String(); !strings.Contains(body, "the picks above") {
		t.Error("/plan with a preview does not say what the run adds")
	}
}

// Mapping a folder from the fix page clears "Needs attention" at once, not at the next scan.
func TestMappedFolderClearsAttention(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.cfg.LibraryRoot = t.TempDir()
	if err := e.st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Frieren", Method: store.FolderNone,
		Confidence: 0.7, Candidates: []int64{154587, 999}, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Frieren/01.mkv", Version: 1, Status: store.FileUnknown,
		ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	const banner = "<strong>Needs attention:</strong>"
	if body := e.page("GET", "/series/154587", nil, 200).Body.String(); !strings.Contains(body, banner) {
		t.Fatal("the seeded folder does not raise the banner")
	}
	rec := e.page("POST", "/series/154587/fix", url.Values{"problem": {"folder"}, "action": {"map"}, "folder": {"Frieren"}}, http.StatusSeeOther)
	if loc, _ := url.Parse(rec.Header().Get("Location")); !strings.Contains(loc.Query().Get("msg"), "does not exist yet; it will be created on the first download") {
		t.Errorf("a missing folder is not named in %q", rec.Header().Get("Location"))
	}
	if body := e.page("GET", "/series/154587", nil, 200).Body.String(); strings.Contains(body, banner) {
		t.Error("the banner stays after the folder was mapped")
	}
}

// The wizard and Connections word a failed connection test with the page and field, never
// with a command or a configuration key.
func TestConnectionErrorsNameNoCommandOrKey(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	bad := []string{"mimamori auth", "qbittorrent.url"}
	check := func(where, body string) {
		t.Helper()
		if !strings.Contains(body, `class="alert bad"`) {
			t.Errorf("%s shows no error:\n%s", where, mainOf(t, body))
		}
		for _, b := range bad {
			if strings.Contains(body, b) {
				t.Errorf("%s says %q", where, b)
			}
		}
	}

	e := newEnv(t)
	e.cfg.QBittorrent.URL = closedURL
	check("Connections", e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200).Body.String())

	w := newEnv(t)
	if err := w.st.DeleteSetting(context.Background(), setup.Setting); err != nil { // not set up yet
		t.Fatal(err)
	}
	loc := w.post("/setup/3/card", url.Values{"group": {"qbittorrent"}, "qbittorrent_url": {closedURL}})
	check("wizard step 3", w.page("GET", loc, nil, 200).Body.String())
	body := w.page("POST", "/settings/anilist", url.Values{"anilist_client_id": {"123"}, "anilist_token": {"nope"}, "return": {"/setup?step=2"}}, 200).Body.String()
	for _, b := range bad {
		if strings.Contains(body, b) {
			t.Errorf("wizard step 2 says %q", b)
		}
	}
}
