// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// holeEnv is Bocchi with 5-12 on disk, AniList progress 4 and the list-progress gate on.
func holeEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	e := newEnv(t)
	for _, p := range []string{"Bocchi/1.mkv", "Bocchi/2.mkv"} {
		if err := e.st.DeleteLocalFile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for ep := 5; ep <= 12; ep++ {
		if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Bocchi/e" + string(rune('a'+ep)) + ".mkv",
			SeriesID: ptr(int64(130003)), EpFrom: ptr(float64(ep)), EpTo: ptr(float64(ep)), Version: 1,
			Status: store.FilePresent, Confidence: 1, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	sr, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.Progress = 4
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	e.do("PUT", "/api/gates", `{"list_progress":{"enabled":true}}`, 200, nil)
	return e
}

func TestGridReasons(t *testing.T) {
	t.Parallel()
	e := holeEnv(t)
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	for _, ep := range d.Grid[:4] {
		if ep.Why != "list_progress" || ep.Reason == "" || len(ep.Files) != 0 {
			t.Errorf("episode %d: %+v", ep.Episode, ep)
		}
	}
	for _, ep := range d.Grid[4:] {
		if ep.Why != "local" || len(ep.Files) != 1 || ep.Reason != "on disk" {
			t.Errorf("episode %d: %+v", ep.Episode, ep)
		}
	}
	if !strings.Contains(d.Next, "1-4") || !strings.Contains(d.Next, "list_progress") || strings.Contains(d.Next, "left out on purpose") {
		t.Errorf("next %q", d.Next)
	}
}

// The page tooltip names the gate for gate vetoes only; other cells keep the plain state word.
func TestGridTooltipGateOnly(t *testing.T) {
	t.Parallel()
	e := holeEnv(t)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	if strings.Contains(body, "(: ") {
		t.Errorf("tooltip with an empty gate in %s", body)
	}
	if !strings.Contains(body, `title="Episode 5: downloaded&#10;Bocchi/`) {
		t.Errorf("episode 5 tooltip changed: %s", body)
	}
}

func TestGridReasonsMCP(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	for _, p := range []string{"Bocchi/1.mkv", "Bocchi/2.mkv"} {
		if err := e.st.DeleteLocalFile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for ep := 5; ep <= 12; ep++ {
		if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Bocchi/e" + string(rune('a'+ep)) + ".mkv",
			SeriesID: ptr(int64(130003)), EpFrom: ptr(float64(ep)), EpTo: ptr(float64(ep)), Version: 1,
			Status: store.FilePresent, Confidence: 1, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	sr, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.Progress = 4
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	e.do("PUT", "/api/gates", `{"list_progress":{"enabled":true}}`, 200, nil)
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "get_series", map[string]any{"series_id": 130003})
	left, _ := m["left_out"].([]any)
	if len(left) != 1 {
		t.Fatalf("left_out %v", m["left_out"])
	}
	l, _ := left[0].(map[string]any)
	if l["ranges"] != "1-4" || l["why"] != "list_progress" || l["reason"] == "" {
		t.Errorf("left_out %v", l)
	}
}

func TestGridNotAiredAndArchived(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var d api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if g := d.Grid[4]; g.Why != "not_aired" || g.Reason == "" {
		t.Errorf("frieren 5: %+v", g)
	}
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "bb", SeriesID: ptr(int64(130003)),
		EpFrom: ptr(3), EpTo: ptr(3), State: store.DownloadCompleted, AddedAt: time.Now().Add(-2 * time.Hour),
		FinishedAt: ptr(time.Now().Add(-time.Hour))}); err != nil {
		t.Fatal(err)
	}
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if g := d.Grid[2]; g.Why != "archived" || !strings.Contains(g.Reason, "grace") {
		t.Errorf("bocchi 3: %+v", g)
	}
}

func TestGridCountUnknown(t *testing.T) {
	t.Parallel()
	sr := store.Series{Episodes: ptr(12)}
	res := wanted.Result{Expected: []int{1, 2}, Wanted: []int{1, 2}, UncertainUpperBound: true}
	g := grid(sr, res, nil, nil, wanted.DefaultGrace)
	if len(g) != 12 || g[1].Why != "" || g[2].Why != "count_unknown" {
		t.Errorf("grid %+v", g)
	}
}

func TestNextStepNamesReasons(t *testing.T) {
	t.Parallel()
	d := &api.SeriesDetail{SeriesView: api.SeriesView{Monitored: true}, Grid: []api.EpisodeView{
		{Episode: 1, State: epSkipped, Gate: "list_progress", Why: "list_progress", Reason: "at or before your AniList progress 2"},
		{Episode: 2, State: epSkipped, Gate: "list_progress", Why: "list_progress", Reason: "at or before your AniList progress 2"},
		{Episode: 3, State: epPresent, Why: "local", Reason: "on disk"},
		{Episode: 4, State: epSkipped, Gate: "ledger", Why: "skipped", Reason: "skipped (user: recap)"},
		{Episode: 5, State: epUnavailable, Why: api.WhyNotAired, Reason: "has not aired yet"},
	}}
	got := nextStep(d, map[string]int{epSkipped: 3, epPresent: 1, epUnavailable: 1}, "")
	want := "Nothing to do: 1-2 held back by list_progress (at or before your AniList progress 2); 4 skipped (user: recap)."
	if got != want {
		t.Errorf("next %q, want %q", got, want)
	}
	d.Grid = d.Grid[2:3]
	if got := nextStep(d, map[string]int{epPresent: 1}, ""); got != "Nothing to do: every episode that has aired is downloaded." {
		t.Errorf("all present: %q", got)
	}
}

// An uncertain upper bound names its real cause: a RELEASING series with a count but no
// next airing episode is not "count unknown".
func TestGridUpperBoundCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status, why, words string
	}{
		{"RELEASING", api.WhyAiringUnknown, "AniList gives no next airing episode; only episodes seen in releases (1-5) are expected"},
		{"CANCELLED", api.WhyCancelled, "cancelled; only episodes seen in releases (1-5) are expected"},
	} {
		sr := store.Series{AiringStatus: tc.status, Episodes: ptr(12), Monitored: true}
		res := wanted.Compute(wanted.Input{Series: wanted.Series{AiringStatus: sr.AiringStatus, Episodes: sr.Episodes, Monitored: true},
			MaxSeen: 5, Now: testNow})
		g := grid(sr, res, nil, nil, wanted.DefaultGrace)
		if len(g) != 12 || g[4].Why != "" {
			t.Fatalf("%s: grid %+v", tc.status, g)
		}
		for _, c := range g[5:] {
			if c.Why != tc.why || !strings.Contains(c.Reason, tc.words) || strings.Contains(c.Reason, "count is unknown") {
				t.Errorf("%s episode %d: %+v", tc.status, c.Episode, c)
			}
		}
	}
}

// noCountEnv makes Bocchi a finished series without an episode count, 1-5 seen in
// releases and on disk.
func noCountEnv(t *testing.T, e *env) {
	t.Helper()
	ctx := context.Background()
	sr, err := e.st.GetSeries(ctx, 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.Episodes, sr.AiringStatus = nil, "FINISHED"
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "cc", Source: "nyaa", Title: "[Grp] Bocchi 01-05"}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseMatch(ctx, "cc", store.ReleaseMatch{SeriesID: ptr(int64(130003)), EpFrom: ptr(1), EpTo: ptr(5), IsBatch: true, Confidence: 1}); err != nil {
		t.Fatal(err)
	}
	for ep := 3; ep <= 5; ep++ {
		if err := e.st.UpsertLocalFile(ctx, store.LocalFile{Path: "Bocchi/n" + string(rune('a'+ep)) + ".mkv",
			SeriesID: ptr(int64(130003)), EpFrom: ptr(float64(ep)), EpTo: ptr(float64(ep)), Version: 1,
			Status: store.FilePresent, Confidence: 1, ScannedAt: testNow, MTime: testNow, ParsedJSON: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNextStepCountUnknown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	noCountEnv(t, e)
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if len(d.Grid) != 5 || !strings.HasPrefix(d.Next, "Nothing to do") || !strings.Contains(d.Next, "only 1-5 are expected") ||
		!strings.Contains(d.Next, "more may exist") {
		t.Errorf("next %q, grid %+v", d.Next, d.Grid)
	}
}

func TestGridCountUnknownMCP(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	noCountEnv(t, e.env)
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "get_series", map[string]any{"series_id": 130003})
	left, _ := m["left_out"].([]any)
	if len(left) != 1 {
		t.Fatalf("left_out %v", m["left_out"])
	}
	l, _ := left[0].(map[string]any)
	if l["ranges"] != "6-" || l["why"] != "count_unknown" || !strings.Contains(l["reason"].(string), "only 1-5 are expected") {
		t.Errorf("left_out %v", l)
	}
}

// A person's skip says "by you"; a state the system set does not.
func TestGridSkippedByYou(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.page("POST", "/series/130003/ignore", url.Values{"action": {"skip"}, "episodes": {"6"}, "reason": {"filler"}}, http.StatusSeeOther)
	if err := e.st.ApplyEpisodeTransitions(context.Background(), []store.EpisodeTransition{{SeriesID: 130003, Episode: 7,
		To: ledger.Unavailable, Actor: ledger.ActorDispatch, Reason: "no release", At: testNow}}); err != nil {
		t.Fatal(err)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if g := d.Grid[5]; g.Why != "skipped" || g.Reason != "skipped by you (filler)" {
		t.Errorf("episode 6: %+v", g)
	}
	if g := d.Grid[6]; g.Why != "unavailable" || strings.Contains(g.Reason, "by you") {
		t.Errorf("episode 7: %+v", g)
	}
}

func TestSeriesPageReasons(t *testing.T) {
	t.Parallel()
	e := holeEnv(t)
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	for _, w := range []string{`<details id="held" open`,
		`title="Episode 1: skipped (list_progress: at or before list progress 4)"`, "Bocchi/ef.mkv"} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q in %s", w, body)
		}
	}
	// With a wanted episode the held block is rendered, but closed.
	if err := e.st.DeleteLocalFile(context.Background(), "Bocchi/em.mkv"); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, `<details id="held">`) {
		t.Errorf("want closed held block while episodes are wanted in %s", body)
	}
	// With the missing episode in flight instead (nothing wanted), it stays closed too.
	if err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "inflight", SeriesID: ptr(int64(130003)),
		EpFrom: ptr(12), EpTo: ptr(12), State: store.DownloadQueued, AddedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, `class="ep in_flight"`) {
		t.Fatalf("episode 12 not in flight in %s", body)
	}
	if !strings.Contains(body, `<details id="held">`) {
		t.Errorf("want closed held block while an episode is in flight in %s", body)
	}
}

func TestSeriesPageCountUnknownLink(t *testing.T) {
	t.Parallel()
	// A RELEASING series with a known count but no next airing episode names that cause,
	// not an unknown count, and gets no fix-the-match link.
	e := holeEnv(t)
	sr, err := e.st.GetSeries(context.Background(), 130003)
	if err != nil {
		t.Fatal(err)
	}
	sr.AiringStatus, sr.NextAiringEp = "RELEASING", nil
	if err := e.st.UpsertSeries(context.Background(), sr); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, "AniList gives no next airing episode") || strings.Contains(body, "the episode count is unknown; set it") {
		t.Errorf("airing-unknown legend wrong in %s", body)
	}

	// No count: the page's next sentence says more episodes may exist.
	e2 := newEnv(t)
	noCountEnv(t, e2)
	body = e2.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(body, "the episode count is unknown, so only 1-5 are expected; more may exist") {
		t.Errorf("no count-unknown sentence in %s", body)
	}
}
