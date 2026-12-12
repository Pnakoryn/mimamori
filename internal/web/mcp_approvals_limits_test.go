// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// list_approvals rows carry approval_id, and approve takes it.
func TestMCPListApprovalsCarryApprovalID(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.approveMode()
	ids := e.queue(1)
	m, _ := e.call(e.session("r", store.ScopeRead), "list_approvals", nil)
	row := items(t, m)[0]
	if row["approval_id"] != float64(ids[0]) {
		t.Fatalf("row %v, want approval_id %d", row, ids[0])
	}
	m, _ = e.call(e.session("a", store.ScopeAct), "approve", map[string]any{"approval_id": row["approval_id"]})
	if d, _ := m["decided"].([]any); len(d) != 1 || len(e.dl.adds) != 1 {
		t.Errorf("approve by approval_id: %v, adds %d", m, len(e.dl.adds))
	}
}

// get_status counts a pending approval while setup is incomplete.
func TestMCPGetStatusCountsApprovalsDuringSetup(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.approveMode()
	e.cfg.LibraryRoot += "/missing"                                                 // setup lacks a readable library
	if err := e.st.DeleteSetting(context.Background(), setup.Setting); err != nil { // not set up yet
		t.Fatal(err)
	}
	e.queue(1)
	m, text := e.call(e.session("r", store.ScopeRead), "get_status", nil)
	if setup, _ := m["setup"].(map[string]any); setup["complete"] != false {
		t.Fatalf("the test needs an incomplete setup: %v", m["setup"])
	}
	if m["approvals_pending"] != float64(1) || !strings.Contains(text, "1 approval pending") {
		t.Errorf("pending during setup: %v %q", m["approvals_pending"], text)
	}
}

// callNotLimited runs a tool and fails the test when the rate limit refused it; a tool
// error of its own (no runner, say) is fine.
func callNotLimited(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError && strings.Contains(resultText(res), "rate limit") {
		t.Fatalf("%s %v was rate limited", name, args)
	}
	return res
}

// A scan-only run draws from no budget, and the documented follow flow (search_catalog,
// follow_series, run_now, get_series) runs in a row after it.
func TestMCPFollowFlowWithinTheLimit(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("agent", store.ScopeAct)
	for range 2 * route.OutboundBurst {
		callNotLimited(t, cs, "run_now", map[string]any{"scan_only": true})
	}
	callNotLimited(t, cs, "search_catalog", map[string]any{"query": "frieren"})
	callNotLimited(t, cs, "follow_series", map[string]any{"anilist_id": 182255})
	callNotLimited(t, cs, "run_now", nil)
	callNotLimited(t, cs, "get_series", map[string]any{"series_id": 154587})
	// The budget is what the three outbound calls left: one more, then refused.
	callNotLimited(t, cs, "search_catalog", map[string]any{"query": "frieren"})
	if msg := e.callErr(cs, "search_catalog", map[string]any{"query": "frieren"}); !strings.Contains(msg, "rate limit") {
		t.Errorf("over the burst: %q", msg)
	}
}

// A library scan over /api (POST /api/runs kind scan) is not limited either; another run is.
func TestAPIScanRunNotLimited(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	bearer := header("Authorization", "Bearer "+a.mcpToken("script", store.ScopeAct))
	for range 2 * route.OutboundBurst {
		if rec := a.do("POST", "/api/runs", `{"kind":"scan"}`, bearer); rec.Code == http.StatusTooManyRequests {
			t.Fatal("a scan run was rate limited")
		}
	}
	for range route.OutboundBurst {
		if rec := a.do("POST", "/api/runs", `{"kind":"run"}`, bearer); rec.Code == http.StatusTooManyRequests {
			t.Fatal("the outbound budget was drawn by scans")
		}
	}
	a.want(a.do("POST", "/api/runs", `{"kind":"run"}`, bearer), http.StatusTooManyRequests)
}

// A grab planned for episodes 4-5 of a 1-12 batch is queued, listed and downloaded as
// 4-5, and says separately that the release holds 1-12.
func TestGrabOfSomeBatchEpisodesListsThem(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent, other := a.session("agent"), a.session("other")
	var plan manual.PlanBody
	call(t, agent, "plan_download", map[string]any{"series_id": 130003, "infohash": hashBatch, "range": "4-5"}, &plan)
	if len(plan.Picks) != 1 || plan.Picks[0].Ranges != "4-5" || plan.Picks[0].Release != "1-12" {
		t.Fatalf("plan %+v", plan.Picks)
	}
	var g manual.GrabBody
	res := call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, &g)
	if len(g.Results) != 1 || g.Results[0].ApprovalID == 0 || !strings.Contains(text(res), "episodes 4-5, the release holds 1-12") {
		t.Fatalf("grab %+v %q", g, text(res))
	}
	var list struct {
		Items []struct {
			Episodes        string `json:"episodes"`
			ReleaseEpisodes string `json:"release_episodes"`
		} `json:"items"`
	}
	call(t, agent, "list_approvals", nil, &list)
	if len(list.Items) != 1 || list.Items[0].Episodes != "4-5" || list.Items[0].ReleaseEpisodes != "1-12" {
		t.Fatalf("approvals %+v", list.Items)
	}
	call(t, other, "approve", map[string]any{"approval_id": g.Results[0].ApprovalID}, nil)
	call(t, agent, "list_downloads", nil, &list)
	if len(list.Items) != 1 || list.Items[0].Episodes != "4-5" || list.Items[0].ReleaseEpisodes != "1-12" {
		t.Fatalf("downloads %+v", list.Items)
	}
	var dls []api.DownloadView
	a.do("GET", "/api/downloads", nil, 200, &dls)
	if len(dls) != 1 || *dls[0].EpFrom != 1 || *dls[0].EpTo != 12 || len(dls[0].Episodes) != 2 {
		t.Errorf("download view %+v", dls)
	}
}

// No tool answer, API reason or series page shows the engine's "ledger:" prefix; a removed
// episode says how to bring it back.
func TestNoLedgerWordsReachTheUser(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	if err := e.st.ApplyEpisodeTransitions(context.Background(), []store.EpisodeTransition{
		{SeriesID: 130003, Episode: 7, To: ledger.AcquiredRemoved, Actor: ledger.ActorLibrary, Reason: "removed_by_user", At: testNow},
		{SeriesID: 130003, Episode: 8, To: ledger.Skipped, Actor: ledger.ActorUser, Reason: "recap", At: testNow},
	}); err != nil {
		t.Fatal(err)
	}
	cs := e.session("r", store.ScopeRead)
	var seen []string
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_series", map[string]any{"series_id": 130003}},
		{"explain", map[string]any{"series_id": 130003, "episode": 7}},
		{"explain", map[string]any{"series_id": 130003, "episode": 8}},
		{"list_wanted", nil},
	} {
		m, text := e.call(cs, c.tool, c.args)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, c.tool+": "+text+" "+string(b))
	}
	seen = append(seen, "api: "+e.page("GET", "/api/series/130003", nil, 200).Body.String(),
		"page: "+e.page("GET", "/series/130003", nil, 200).Body.String())
	all := strings.Join(seen, "\n")
	for _, s := range seen {
		if strings.Contains(s, "ledger:") || strings.Contains(s, "per the downloads table") {
			t.Errorf("internal words in %s", s)
		}
	}
	if !strings.Contains(all, gates.RemovedWords) {
		t.Errorf("no %q anywhere", gates.RemovedWords)
	}
}
