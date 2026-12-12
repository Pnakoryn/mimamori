// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// decide records one decision of a new run about a release for episodes from..to of Bocchi.
func (e *mcpToolEnv) decide(run int64, hash, title, verdict string, from, to int, reasons ...string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: hash, Source: "nyaa", Title: title}, testNow); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SetReleaseMatch(ctx, hash, store.ReleaseMatch{SeriesID: ptr(int64(130003)), EpFrom: &from, EpTo: &to}); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SaveDecisions(ctx, []store.Decision{{RunID: run, InfoHash: hash, SeriesID: ptr(int64(130003)), Verdict: verdict, Reasons: reasons}}); err != nil {
		e.t.Fatal(err)
	}
}

// TestCauseNamedEverywhere: the first sentence of explain, the "Next:" line of the series
// page and get_series name the cause and the action that resolves it.
func TestCauseNamedEverywhere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(e *mcpToolEnv)
		kind  string
		want  string
		// held is the gate list_wanted names, "" when it lists none.
		held string
	}{
		{"approval", func(e *mcpToolEnv) { e.queue(1) }, api.CauseApproval, "Approve it in the queue", "approval"},
		{"run limit", func(e *mcpToolEnv) {
			run, _ := e.st.StartRun(context.Background(), "run", false, testNow)
			e.decide(run, "aa", "[Grp] Bocchi 03", store.VerdictSkipped, 3, 3, "run cap: at most 2 downloads per run")
		}, api.CauseLimit, "per-run limit", "run_caps"},
		{"group lock", func(e *mcpToolEnv) {
			if err := e.st.SetGroupLock(context.Background(), 130003, "Zorro", testNow); err != nil {
				t.Fatal(err)
			}
			run, _ := e.st.StartRun(context.Background(), "run", false, testNow)
			e.decide(run, "aa", "[Grp] Bocchi 03", store.VerdictRejected, 3, 3, "locked to Zorro")
		}, api.CauseGroupLock, "Zorro", ""},
		{"failed download", func(e *mcpToolEnv) {
			err := e.st.UpsertDownload(context.Background(), store.Download{InfoHash: "ff", SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
				State: store.DownloadFailed, Error: "no space left", AddedAt: testNow})
			if err != nil {
				t.Fatal(err)
			}
		}, api.CauseFailed, "no space left", ""},
		{"nothing", func(e *mcpToolEnv) {
			e.do("PATCH", "/api/series/130003", map[string]any{"download": "nothing"}, 200, nil)
		}, api.CauseNothing, "set to download nothing", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newMCPToolEnv(t)
			e.approveMode()
			tc.setup(e)
			cs := e.session("r", store.ScopeRead)

			var d api.SeriesDetail
			e.do("GET", "/api/series/130003", nil, 200, &d)
			if d.Cause == nil || d.Cause.Kind != tc.kind || !strings.Contains(d.Cause.Text, tc.want) {
				t.Fatalf("cause %+v, want kind %s with %q", d.Cause, tc.kind, tc.want)
			}
			if !strings.Contains(d.Next, d.Cause.Text) {
				t.Errorf("next %q lacks the cause", d.Next)
			}

			// What an agent reads names no group; the page names it.
			agent := d.Cause.AgentText()
			if strings.Contains(agent, "Zorro") {
				t.Errorf("agent text %q names the group", agent)
			}
			var x ledger.Explanation
			e.do("GET", "/api/explain?series=130003&episode=3", nil, 200, &x)
			if !strings.HasPrefix(x.Summary, agent) {
				t.Errorf("explain starts %q, want %q", x.Summary, agent)
			}
			e.do("GET", "/api/explain?series=130003", nil, 200, &x)
			if !strings.HasPrefix(x.Summary, agent) {
				t.Errorf("series explain starts %q, want %q", x.Summary, agent)
			}
			if tc.kind == api.CauseNothing && strings.Contains(x.Summary, "list_status") {
				t.Errorf("internal words: %q", x.Summary)
			}

			_, text := e.call(cs, "explain", map[string]any{"series_id": 130003, "episode": 3})
			if !strings.HasPrefix(text, agent) {
				t.Errorf("tool explain %q", text)
			}
			m, text := e.call(cs, "get_series", map[string]any{"series_id": 130003})
			if m["next"] != strings.Replace(d.Next, d.Cause.Text, agent, 1) || !strings.Contains(text, agent) {
				t.Errorf("get_series next %v, text %q", m["next"], text)
			}

			page := e.page("GET", "/series/130003", nil, 200).Body.String()
			if want := "<strong>Next:</strong> " + html.EscapeString(d.Cause.Text); !strings.Contains(page, want) {
				t.Errorf("page lacks %q", want)
			}

			m, _ = e.call(cs, "list_wanted", map[string]any{"series_id": 130003})
			items, _ := m["items"].([]any)
			var held []any
			if len(items) > 0 {
				held, _ = items[0].(map[string]any)["held"].([]any)
			}
			var gates []string
			for _, h := range held {
				gates = append(gates, fmt.Sprint(h.(map[string]any)["gate"]))
			}
			if tc.held != "" && !strings.Contains(strings.Join(gates, ","), tc.held) {
				t.Errorf("list_wanted held %v, want %s", held, tc.held)
			}
		})
	}
}

// The cause leads the explanation of an episode only when it holds that episode: not for one
// the user skipped, and not for a wanted one the waiting pick does not cover.
func TestExplainCauseOnlyForItsEpisodes(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.approveMode()
	e.queue(1) // episode 3 waits for approval
	if _, err := ledger.Skip(context.Background(), e.st, 130003, []int{5}, "", testNow); err != nil {
		t.Fatal(err)
	}
	const cause = "A pick waits for your approval."
	for ep, want := range map[int]string{3: cause, 5: "Episode 5 is skipped.", 9: "It is wanted: the next check looks for it."} {
		var x ledger.Explanation
		e.do("GET", fmt.Sprintf("/api/explain?series=130003&episode=%d", ep), nil, 200, &x)
		if !strings.HasPrefix(x.Summary, want) || (ep != 3 && strings.Contains(x.Summary, cause)) {
			t.Errorf("episode %d: %q, want it to start %q", ep, x.Summary, want)
		}
	}
}

// A run limit holds the picks it skipped, not every wanted episode of the series.
func TestLimitCauseNamesHeldPicksOnly(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	run, _ := e.st.StartRun(context.Background(), "run", false, testNow)
	e.decide(run, "aa", "[Grp] Bocchi 03", store.VerdictSkipped, 3, 3, "run cap: at most 2 downloads per run")
	e.decide(run, "bb", "[Grp] Bocchi 04", store.VerdictRejected, 4, 4, "below the minimum resolution")

	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.Cause == nil || d.Cause.Kind != api.CauseLimit || d.Cause.Ranges != "3" {
		t.Fatalf("cause %+v, want the limit holding episode 3", d.Cause)
	}
	cs := e.session("r", store.ScopeRead)
	for _, tool := range []string{"get_series", "list_wanted"} {
		m, _ := e.call(cs, tool, map[string]any{"series_id": 130003})
		if out := fmt.Sprint(m); !strings.Contains(out, "gate:run_caps ranges:3 ") {
			t.Errorf("%s: %v, want the limit holding episode 3 only", tool, out)
		}
	}
	var x ledger.Explanation
	e.do("GET", "/api/explain?series=130003&episode=9", nil, 200, &x)
	if strings.Contains(x.Summary, "limit") {
		t.Errorf("episode 9 is not held by the limit: %q", x.Summary)
	}
}

// A pick the latest run capped holds nothing once its episode downloads another way: the
// limit is not the cause of the episodes still wanted, on any surface.
func TestLimitCauseEndsWhenHeldEpisodeIsNoLongerWanted(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	e.decide(run, "aa", "[Grp] Bocchi 03", store.VerdictSkipped, 3, 3, "run cap: at most 2 downloads per run")
	// Episode 3 was fetched through the manual search.
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "mm", SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
		State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}

	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if d.WantedRanges != "4-12" {
		t.Fatalf("wanted %q, want 4-12", d.WantedRanges)
	}
	if (d.Cause != nil && d.Cause.Kind == api.CauseLimit) || strings.Contains(d.Next, "limit") {
		t.Errorf("cause %+v, next %q: the limit holds nothing", d.Cause, d.Next)
	}
	var x ledger.Explanation
	for _, q := range []string{"", "&episode=9"} {
		e.do("GET", "/api/explain?series=130003"+q, nil, 200, &x)
		if strings.Contains(x.Summary, "limit") {
			t.Errorf("explain%s: %q", q, x.Summary)
		}
	}
	cs := e.session("r", store.ScopeRead)
	for _, tool := range []string{"get_series", "list_wanted"} {
		m, text := e.call(cs, tool, map[string]any{"series_id": 130003})
		if out := fmt.Sprint(m) + text; strings.Contains(out, "run_caps") || strings.Contains(out, "limit (") {
			t.Errorf("%s: %s", tool, out)
		}
	}
	if page := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(page, "Held back by the") {
		t.Error("the series page names the limit")
	}
}

// TestCausePrecedence sets up every cause together with each one later in the documented order, all
// about Bocchi's episode 4: the earlier one wins, and the Next line, the API, get_series,
// explain (series and episode 4) and list_wanted's held agree. A series' own choice ("Nothing",
// "Only new") leads only while no episode is wanted; with a wanted one the later causes decide.
func TestCausePrecedence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	id := ptr(int64(130003))
	fatal := func(e *mcpToolEnv, err error) {
		e.t.Helper()
		if err != nil {
			e.t.Fatal(err)
		}
	}
	choose := func(choice string) func(e *mcpToolEnv) {
		return func(e *mcpToolEnv) {
			e.do("PATCH", "/api/series/130003", map[string]any{"download": choice}, 200, nil)
		}
	}
	conds := []struct {
		kind  string
		setup func(e *mcpToolEnv)
	}{
		{api.CauseNothing, choose("nothing")},
		{api.CauseOnlyNew, choose("new_only")},
		{api.CauseApproval, func(e *mcpToolEnv) { e.queue(2) }}, // picks for episodes 3 and 4
		{api.CauseLimit, func(e *mcpToolEnv) {
			run, _ := e.st.StartRun(ctx, "run", false, testNow)
			e.decide(run, "cc", "[Grp] Bocchi 04", store.VerdictSkipped, 4, 4, "run cap: at most 2 downloads per run")
		}},
		{api.CauseGroupLock, func(e *mcpToolEnv) {
			fatal(e, e.st.UpsertRelease(ctx, store.Release{InfoHash: "dd", Source: "nyaa", Title: "[GroupA] Bocchi - 04"}, testNow))
			fatal(e, e.st.SetReleaseMatch(ctx, "dd", store.ReleaseMatch{SeriesID: id, EpFrom: ptr(4), EpTo: ptr(4),
				Confidence: 1, Parsed: map[string]string{"Group": "GroupA"}}))
			fatal(e, e.st.SetGroupLock(ctx, 130003, "GroupA", testNow))
			fatal(e, e.st.UpsertDownload(ctx, store.Download{InfoHash: "dd", SeriesID: id, EpFrom: ptr(4), EpTo: ptr(4), State: store.DownloadFailed, AddedAt: testNow}))
		}},
		{api.CauseGaveUp, func(e *mcpToolEnv) { deadReleases(e, 130003, 4) }},
		{api.CauseRefused, func(e *mcpToolEnv) {
			fatal(e, e.st.UpsertDownload(ctx, store.Download{InfoHash: "rr", SeriesID: id, EpFrom: ptr(4), EpTo: ptr(4), State: store.DownloadFailed, AddedAt: testNow,
				Error: (&client.InTheWayError{Path: "/library/Bocchi/Bocchi - 04.mkv"}).Error()}))
		}},
		{api.CauseFailed, func(e *mcpToolEnv) {
			fatal(e, e.st.UpsertDownload(ctx, store.Download{InfoHash: "ee", SeriesID: id, EpFrom: ptr(4), EpTo: ptr(4), State: store.DownloadFailed, AddedAt: testNow}))
		}},
		{api.CauseBackoff, func(e *mcpToolEnv) {
			fatal(e, e.st.SaveSearchState(ctx, store.SearchState{SeriesID: 130003, Attempts: 1, LastSearchAt: testNow,
				NextSearchAt: testNow.Add(6 * time.Hour), Wanted: []int{3, 4, 5, 6, 7, 8, 9, 10, 11, 12}}))
		}},
		{api.CauseNeverSearched, func(*mcpToolEnv) {}}, // the state of a new series
	}
	type tcase struct {
		name   string
		setups []func(e *mcpToolEnv)
		want   string
		wanted string // the wanted episodes
	}
	var cases []tcase
	request := func(e *mcpToolEnv) {
		_, err := ledger.Request(ctx, e.st, 130003, []int{4}, "", testNow)
		fatal(e, err)
	}
	for i, c := range conds {
		choice := c.kind == api.CauseNothing || c.kind == api.CauseOnlyNew
		for _, later := range conds[i+1:] {
			if later.kind == api.CauseOnlyNew {
				continue // one choice per series
			}
			if c.kind == api.CauseRefused && later.kind == api.CauseFailed {
				continue // both are the series' last download: the later row is the one
			}
			if c.kind == api.CauseNothing {
				// "Nothing" wins over an explicit request too.
				cases = append(cases,
					tcase{c.kind + " leads " + later.kind + ", nothing wanted", []func(*mcpToolEnv){c.setup, later.setup}, c.kind, ""},
					tcase{c.kind + " leads " + later.kind + " over a request", []func(*mcpToolEnv){c.setup, request, later.setup}, c.kind, ""})
				continue
			}
			if choice {
				cases = append(cases,
					tcase{c.kind + " leads " + later.kind + ", nothing wanted", []func(*mcpToolEnv){c.setup, later.setup}, c.kind, ""},
					tcase{c.kind + " with a wanted episode: " + later.kind, []func(*mcpToolEnv){c.setup, request, later.setup}, later.kind, "4"})
				continue
			}
			cases = append(cases, tcase{c.kind + " leads " + later.kind, []func(*mcpToolEnv){c.setup, later.setup}, c.kind, "3-12"})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newMCPToolEnv(t)
			e.approveMode()
			for _, setup := range tc.setups {
				setup(e)
			}
			cs := e.session("r", store.ScopeRead)

			var d api.SeriesDetail
			e.do("GET", "/api/series/130003", nil, 200, &d)
			if d.Cause == nil || d.Cause.Kind != tc.want {
				t.Fatalf("cause %+v (wanted %q), want %s", d.Cause, d.WantedRanges, tc.want)
			}
			if d.WantedRanges != tc.wanted {
				t.Fatalf("wanted %q, want %q", d.WantedRanges, tc.wanted)
			}
			if !strings.Contains(d.Next, d.Cause.Text) {
				t.Errorf("next %q lacks the cause %q", d.Next, d.Cause.Text)
			}
			if (d.LockedOut != "") != (tc.want == api.CauseGroupLock) {
				t.Errorf("locked_out %q with cause %s", d.LockedOut, tc.want)
			}
			page := e.page("GET", "/series/130003", nil, 200).Body.String()
			if want := "<strong>Next:</strong> " + html.EscapeString(d.Next); !strings.Contains(page, want) {
				t.Errorf("page lacks %q", want)
			}
			agent := d.Cause.AgentText() // what an agent reads: no group name
			m, text := e.call(cs, "get_series", map[string]any{"series_id": 130003})
			if m["next"] != strings.Replace(d.Next, d.Cause.Text, agent, 1) || !strings.Contains(text, agent) {
				t.Errorf("get_series next %v, text %q", m["next"], text)
			}
			var x ledger.Explanation
			for _, q := range []string{"", "&episode=4"} {
				e.do("GET", "/api/explain?series=130003"+q, nil, 200, &x)
				if !strings.HasPrefix(x.Summary, agent) {
					t.Errorf("explain%s starts %q, want %q", q, x.Summary, agent)
				}
			}
			_, text = e.call(cs, "explain", map[string]any{"series_id": 130003, "episode": 4})
			if !strings.HasPrefix(text, agent) {
				t.Errorf("tool explain %q", text)
			}
			m, _ = e.call(cs, "list_wanted", map[string]any{"series_id": 130003})
			held := fmt.Sprint(m["items"])
			for gate, kind := range map[string]string{"gate:approval": api.CauseApproval, "gate:run_caps": api.CauseLimit} {
				if strings.Contains(held, gate) != (tc.want == kind) {
					t.Errorf("list_wanted %s with cause %s: %s", gate, tc.want, held)
				}
			}
			if tc.wanted == "4" {
				// Episode 3 is left out by the series' choice, whatever holds episode 4.
				e.do("GET", "/api/explain?series=130003&episode=3", nil, 200, &x)
				if !strings.HasPrefix(x.Summary, "This series is set to download") {
					t.Errorf("explain of the left-out episode 3: %q", x.Summary)
				}
			}
		})
	}

	// An episode wanted since the last search (12 aired) cancels the backoff, as the planner
	// does: the next run searches at once, so no surface says it waits.
	t.Run("backoff ends with a newly wanted episode", func(t *testing.T) {
		e := newMCPToolEnv(t)
		fatal(e, e.st.SaveSearchState(ctx, store.SearchState{SeriesID: 130003, Attempts: 1, LastSearchAt: testNow,
			NextSearchAt: testNow.Add(6 * time.Hour), Wanted: []int{3, 4, 5, 6, 7, 8, 9, 10, 11}}))
		const waits = "found nothing usable"
		var d api.SeriesDetail
		e.do("GET", "/api/series/130003", nil, 200, &d)
		if d.Cause != nil || strings.Contains(d.Next, waits) {
			t.Errorf("cause %+v, next %q: the backoff no longer holds", d.Cause, d.Next)
		}
		if page := e.page("GET", "/series/130003", nil, 200).Body.String(); strings.Contains(page, waits) {
			t.Error("the series page names the backoff")
		}
		cs := e.session("r", store.ScopeRead)
		if m, text := e.call(cs, "get_series", map[string]any{"series_id": 130003}); m["next"] != d.Next || strings.Contains(text, waits) {
			t.Errorf("get_series next %v, text %q", m["next"], text)
		}
		var x ledger.Explanation
		for _, q := range []string{"", "&episode=4", "&episode=12"} {
			e.do("GET", "/api/explain?series=130003"+q, nil, 200, &x)
			if strings.Contains(x.Summary, waits) {
				t.Errorf("explain%s: %q", q, x.Summary)
			}
		}
		if _, text := e.call(cs, "explain", map[string]any{"series_id": 130003, "episode": 12}); strings.Contains(text, waits) {
			t.Errorf("tool explain %q", text)
		}
	})
}

// A pick in the queue or a failed download for an episode that has arrived another way is not
// the cause of the episodes still wanted.
func TestStaleApprovalAndFailedDownloadAreNoCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, stale := range map[string]func(e *mcpToolEnv){
		api.CauseApproval: func(e *mcpToolEnv) { e.queue(1) }, // a pick for episode 3
		api.CauseFailed: func(e *mcpToolEnv) {
			if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "ee", SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
				State: store.DownloadFailed, AddedAt: testNow}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMCPToolEnv(t)
			e.approveMode()
			stale(e)
			// Episode 3 is no longer wanted: the user skipped it.
			if _, err := ledger.Skip(ctx, e.st, 130003, []int{3}, "", testNow); err != nil {
				t.Fatal(err)
			}
			var d api.SeriesDetail
			e.do("GET", "/api/series/130003", nil, 200, &d)
			if d.WantedRanges != "4-12" {
				t.Fatalf("wanted %q, want 4-12", d.WantedRanges)
			}
			if d.Cause != nil && d.Cause.Kind == name {
				t.Errorf("cause %+v for episodes %s", d.Cause, d.WantedRanges)
			}
			m, _ := e.call(e.session("r", store.ScopeRead), "list_wanted", map[string]any{"series_id": 130003})
			if held := fmt.Sprint(m["items"]); strings.Contains(held, "gate:approval") {
				t.Errorf("list_wanted holds an approval: %s", held)
			}
		})
	}
}

// The page, explain and get_series derive one cause, also for a series locked to a group whose
// only release of episode 4 failed: the lock leads over the failed download, a pending
// approval over the lock.
func TestLockedOutSeriesHasOneCauseEverywhere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		approval bool
		kind     string
	}{
		{"the locked group's only release failed", false, api.CauseGroupLock},
		{"a pick waits for approval too", true, api.CauseApproval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newMCPToolEnv(t)
			e.approveMode()
			ctx := context.Background()
			if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "aa", Source: "nyaa", Title: "[GroupA] Bocchi - 04"}, testNow); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetReleaseMatch(ctx, "aa", store.ReleaseMatch{SeriesID: ptr(int64(130003)), EpFrom: ptr(4), EpTo: ptr(4),
				Confidence: 1, Parsed: map[string]string{"Group": "GroupA"}}); err != nil {
				t.Fatal(err)
			}
			if err := e.st.SetGroupLock(ctx, 130003, "GroupA", testNow); err != nil {
				t.Fatal(err)
			}
			if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "aa", SeriesID: ptr(int64(130003)), State: store.DownloadFailed, AddedAt: testNow}); err != nil {
				t.Fatal(err)
			}
			if tc.approval {
				e.queue(1)
			}

			var d api.SeriesDetail
			e.do("GET", "/api/series/130003", nil, 200, &d)
			if d.Cause == nil || d.Cause.Kind != tc.kind {
				t.Fatalf("cause %+v, want %s", d.Cause, tc.kind)
			}
			locked := tc.kind == api.CauseGroupLock
			if (d.LockedOut == "GroupA") != locked || (locked && !strings.Contains(d.Cause.Text, "locked to GroupA")) {
				t.Errorf("locked_out %q, cause %q", d.LockedOut, d.Cause.Text)
			}
			agent := d.Cause.AgentText() // without the group's name
			var x ledger.Explanation
			e.do("GET", "/api/explain?series=130003", nil, 200, &x)
			if !strings.HasPrefix(x.Summary, agent) {
				t.Errorf("explain starts %q, want %q", x.Summary, agent)
			}
			m, text := e.call(e.session("r", store.ScopeRead), "get_series", map[string]any{"series_id": 130003})
			if m["next"] != strings.Replace(d.Next, d.Cause.Text, agent, 1) || !strings.Contains(text, agent) || strings.Contains(text, "GroupA") {
				t.Errorf("get_series next %v, text %q", m["next"], text)
			}
			if lo, _ := m["locked_out"].(string); (lo == "GroupA") != locked {
				t.Errorf("get_series locked_out %q", lo)
			}
			page := e.page("GET", "/series/130003", nil, 200).Body.String()
			if want := "<strong>Next:</strong> " + html.EscapeString(d.Cause.Text); !strings.Contains(page, want) {
				t.Errorf("page lacks %q", want)
			}
			if got := strings.Contains(page, "nothing from it qualifies") || strings.Contains(page, ">Search</a>"); got != locked {
				t.Errorf("page names or offers to remove the lock: %v, want %v", got, locked)
			}
			if got := strings.Contains(e.dashboard(), "locked to GroupA and nothing from it qualifies"); got != locked {
				t.Errorf("dashboard names the lock: %v, want %v", got, locked)
			}
		})
	}
}

// A download the built-in client refused is the series' cause: the page and the dashboard
// name the file in the way and say nothing was written over it, the page offers "Try again";
// an agent gets the file in in_the_way only, not in the text.
func TestRefusedDownloadNamesTheFileInTheWay(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	const path = "/library/Bocchi the Rock!/Bocchi - 04.mkv"
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "rr", SeriesID: ptr(int64(130003)), EpFrom: ptr(4), EpTo: ptr(4),
		State: store.DownloadFailed, AddedAt: testNow, Error: (&client.InTheWayError{Path: path}).Error()}); err != nil {
		t.Fatal(err)
	}
	var d api.SeriesDetail
	e.do("GET", "/api/series/130003", nil, 200, &d)
	if c := d.Cause; c == nil || c.Kind != api.CauseRefused || c.Action != api.ActionRetry || c.Path != path ||
		!strings.Contains(c.Text, path) || !strings.Contains(c.Text, "nothing was written over it") {
		t.Fatalf("cause %+v", d.Cause)
	}
	page := e.page("GET", "/series/130003", nil, 200).Body.String()
	if !strings.Contains(page, html.EscapeString(d.Cause.Text)) || !strings.Contains(page, `action="/series/130003/retry"`) {
		t.Error("the series page lacks the refusal or its Try again")
	}
	dash := e.page("GET", "/", nil, 200).Body.String()
	i := strings.Index(dash, `id="needs-you"`)
	if i < 0 || !strings.Contains(dash[i:], `href="/series/130003"`) || !strings.Contains(dash[i:], html.EscapeString(path)) {
		t.Error("the dashboard's Needs you lacks the refused series")
	}
	cs := e.session("r", store.ScopeRead)
	m, text := e.call(cs, "get_series", map[string]any{"series_id": 130003})
	if m["in_the_way"] != path || strings.Contains(text, path) || !strings.Contains(text, "nothing was written over it") {
		t.Errorf("get_series in_the_way %v, text %q", m["in_the_way"], text)
	}
}

func TestDashboardListsBlockedSeries(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	if err := e.st.SetGroupLock(ctx, 130003, "Zorro", testNow); err != nil {
		t.Fatal(err)
	}
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	e.decide(run, "aa", "[Grp] Bocchi 03", store.VerdictRejected, 3, 3, "locked to Zorro")
	if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: "ff", SeriesID: ptr(int64(154587)), EpFrom: ptr(1), EpTo: ptr(1),
		State: store.DownloadFailed, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	page := e.page("GET", "/", nil, 200).Body.String()
	i := strings.Index(page, `id="needs-you"`)
	if i < 0 {
		t.Fatal("no Needs you")
	}
	needs := page[i:]
	for _, want := range []string{`href="/series/130003"`, `href="/series/154587"`, "Zorro", "last download failed"} {
		if !strings.Contains(needs, want) {
			t.Errorf("Needs you lacks %q", want)
		}
	}
}

// deadReleases records three releases of the episode that did not download: a failed one, a
// timed-out one and one gone from the client.
func deadReleases(e *mcpToolEnv, seriesID int64, ep int) {
	e.t.Helper()
	for i, d := range []store.Download{
		{State: store.DownloadFailed, Error: "tracker error"},
		{State: store.DownloadRemoved, Error: "stalled: no progress for 6h0m0s", Progress: 0.4},
		{State: store.DownloadRemoved, Error: "no longer in the client"},
	} {
		d.InfoHash, d.SeriesID, d.EpFrom, d.EpTo, d.AddedAt = fmt.Sprintf("dead%d-%d", ep, i), &seriesID, &ep, &ep, testNow
		if err := e.st.UpsertDownload(context.Background(), d); err != nil {
			e.t.Fatal(err)
		}
	}
}

// A series whose episode had three dead releases needs the owner: the dashboard lists it
// under "Series that cannot download", and Download again ends the cause.
func TestGaveUpSeriesNeedsYou(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	deadReleases(e, 154587, 2)
	var d api.SeriesDetail
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if d.Cause == nil || d.Cause.Kind != api.CauseGaveUp || !d.Cause.NeedsYou() || d.Cause.Ranges != "2" ||
		d.Cause.Action != api.ActionSearch {
		t.Fatalf("cause %+v", d.Cause)
	}
	page := e.page("GET", "/", nil, 200).Body.String()
	i := strings.Index(page, `id="needs-you"`)
	if i < 0 {
		t.Fatal("no Needs you")
	}
	needs := page[i:]
	for _, want := range []string{"Series that cannot download", `href="/series/154587"`, "Gave up after 3 releases that did not download"} {
		if !strings.Contains(needs, want) {
			t.Errorf("Needs you lacks %q", want)
		}
	}
	if _, err := ledger.Request(context.Background(), e.st, 154587, []int{2}, "", testNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.do("GET", "/api/series/154587", nil, 200, &d)
	if d.Cause != nil && d.Cause.Kind == api.CauseGaveUp {
		t.Errorf("after Download again: cause %+v", d.Cause)
	}
}

// An explanation of one episode names no release for another; the picked decision is on the
// first page and a cursor leads to the rest.
func TestExplainDecisionsCoverEpisodeAndPage(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	old, _ := e.st.StartRun(ctx, "run", false, testNow.Add(-time.Hour))
	e.decide(old, "p12", "[Grp] Bocchi 12", store.VerdictPicked, 12, 12, "ranked 1st of 1")
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	for i := range 4 {
		e.decide(run, fmt.Sprintf("r%d", i), fmt.Sprintf("[Grp%d] Bocchi 03", i), store.VerdictRejected, 3, 3, "below the minimum resolution")
	}
	cs := e.session("r", store.ScopeRead)

	var x ledger.Explanation
	e.do("GET", "/api/explain?series=130003&episode=3", nil, 200, &x)
	if x.TotalDecisions != 4 || strings.Contains(x.Summary, "Bocchi 12") {
		t.Errorf("episode 3: %d decisions, summary %q", x.TotalDecisions, x.Summary)
	}
	for _, d := range x.Decisions {
		if d.InfoHash == "p12" {
			t.Errorf("episode 3 names the release of episode 12: %+v", d)
		}
	}

	e.do("GET", "/api/explain?series=130003&limit=2", nil, 200, &x)
	if len(x.Decisions) != 2 || x.Decisions[0].InfoHash != "p12" || x.NextCursor == "" || x.TotalDecisions != 5 {
		t.Fatalf("first page %+v", x)
	}
	if !strings.Contains(x.Summary, "The release picked") {
		t.Errorf("summary %q", x.Summary)
	}
	var next ledger.Explanation
	e.do("GET", "/api/explain?series=130003&limit=2&cursor="+x.NextCursor, nil, 200, &next)
	if len(next.Decisions) != 2 || next.Decisions[0].InfoHash == "p12" {
		t.Errorf("second page %+v", next)
	}
	m, _ := e.call(cs, "explain", map[string]any{"series_id": 130003, "limit": 2})
	if ds, _ := m["decisions"].([]any); len(ds) != 2 || m["next_cursor"] == "" {
		t.Errorf("tool page %v", m)
	}
}

// Over a log of 200 decisions, the explanation of one episode lists exactly that episode's
// decisions (ListEpisodeDecisions, one query, see internal/store), and the pages cover each once.
func TestExplainEpisodeDecisionsOverLargeLog(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	want := map[string]bool{}
	for i := range 200 {
		run, _ := e.st.StartRun(ctx, "run", false, testNow.Add(time.Duration(i-200)*time.Minute))
		hash, ep := fmt.Sprintf("h%03d", i), i%10+3
		e.decide(run, hash, fmt.Sprintf("[Grp] Bocchi %02d", ep), store.VerdictRejected, ep, ep, "below the minimum resolution")
		if ep == 5 {
			want[hash] = true
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("the cursor does not end")
		}
		var x ledger.Explanation
		e.do("GET", "/api/explain?series=130003&episode=5&limit=7&cursor="+cursor, nil, 200, &x)
		if x.TotalDecisions != len(want) {
			t.Fatalf("total %d, want %d", x.TotalDecisions, len(want))
		}
		for _, d := range x.Decisions {
			if !want[d.InfoHash] || seen[d.InfoHash] || !strings.HasSuffix(d.Release, " 05") {
				t.Errorf("decision %+v: not of episode 5, or twice", d)
			}
			seen[d.InfoHash] = true
		}
		if cursor = x.NextCursor; cursor == "" {
			break
		}
	}
	if len(seen) != len(want) {
		t.Errorf("the pages list %d decisions, want %d", len(seen), len(want))
	}
}

// An episode on disk says so in the owner's words, and not that no search found a release.
func TestExplainEpisodeOnDisk(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	var x ledger.Explanation
	e.do("GET", "/api/explain?series=130003&episode=1", nil, 200, &x)
	if !strings.Contains(x.Summary, "It is on disk, so nothing is searched for it.") {
		t.Errorf("summary %q lacks the on-disk sentence", x.Summary)
	}
	for _, bad := range []string{"not wanted: local", "No decision about a release"} {
		if strings.Contains(x.Summary, bad) {
			t.Errorf("summary %q says %q", x.Summary, bad)
		}
	}
}

// Each cell of the episode grid is a link to the episode's explanation, which the Details tab shows.
func TestMissingCellLeadsToExplanation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	page := e.page("GET", "/series/130003", nil, 200).Body.String()
	_, tape, _ := strings.Cut(page, `class="tape"`)
	tape, _, _ = strings.Cut(tape, "</ol>")
	cells := strings.Split(tape, "<li ")[1:]
	if len(cells) != 12 {
		t.Fatalf("%d cells", len(cells))
	}
	for _, c := range cells {
		if !strings.Contains(c, `<a href="/series/130003?episode=`) || strings.Contains(c, "tab=details") || !strings.Contains(c, `class="sr-only"`) {
			t.Errorf("a cell that is no link, or says nothing but in its title: %s", c)
		}
	}
	detail := e.page("GET", "/series/130003?episode=3", nil, 200).Body.String()
	if !strings.Contains(detail, `id="episode-detail"`) || !strings.Contains(detail, "Episode 3: missing") ||
		!strings.Contains(detail, "have not been searched for yet") || !strings.Contains(detail, `class="tape"`) {
		_, section, _ := strings.Cut(detail, `id="episode-detail"`)
		t.Errorf("overview tab: %s", section)
	}
	present := e.page("GET", "/series/130003?tab=details&episode=1", nil, 200).Body.String() // an old link
	if !strings.Contains(present, "Bocchi/1.mkv") {
		t.Error("the file of an episode on disk is not shown")
	}
}

// The episode panel says when the series was last searched and when the next search is.
func TestEpisodePanelSearchState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/series/154587?episode=12", nil, 200).Body.String()
	_, section, _ := strings.Cut(body, `id="episode-detail"`)
	if !strings.Contains(section, "Never searched yet") {
		t.Errorf("no search state: %s", section)
	}
	now := testNow
	if err := e.st.SaveSearchState(context.Background(), store.SearchState{SeriesID: 154587, Attempts: 3,
		LastSearchAt: now.Add(-2 * time.Hour), NextSearchAt: now.Add(4 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	body = e.page("GET", "/series/154587?episode=12", nil, 200).Body.String()
	_, section, _ = strings.Cut(body, `id="episode-detail"`)
	for _, want := range []string{"Last searched 2h", "3 searches so far", "the next search is in 4h"} {
		if !strings.Contains(section, want) {
			t.Errorf("panel lacks %q: %s", want, section)
		}
	}
}
