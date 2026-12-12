// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// actEnv is a manual env in mode approve with a Syncer, served over HTTP with two act tokens.
type actEnv struct {
	*manualEnv
	ts     *httptest.Server
	tokens map[string]string
}

func newActEnv(t *testing.T) *actEnv {
	t.Helper()
	m := newManualEnv(t)
	withSyncer(m.env, "anilist")
	m.cfg.Mode = config.ModeApprove
	a := &actEnv{manualEnv: m, tokens: map[string]string{}}
	a.ts = httptest.NewServer(m.srv.Handler())
	t.Cleanup(a.ts.Close)
	for _, name := range []string{"agent", "other"} {
		tok, hash, err := GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.st.CreateAPIToken(context.Background(), name, hash, store.ScopeAct, testNow); err != nil {
			t.Fatal(err)
		}
		a.tokens[name] = tok
	}
	return a
}

func (a *actEnv) session(name string) *mcp.ClientSession {
	a.t.Helper()
	cs, err := httpClientSession(a.t, a.ts.URL, a.tokens[name])
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call runs a tool and returns the result; the structured output is decoded into out.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if out != nil {
		if res.IsError {
			t.Fatalf("%s failed: %s", tool, text(res))
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s output: %v (%s)", tool, err, b)
		}
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

// An agent follows a show and gets its episodes queued in mode approve; another token
// approves them, the token that queued them cannot.
// The outputs of the act tools as the tests read them (the types are internal/web/mcp's).
type (
	mcpFollowOut struct {
		Series struct {
			SeriesID int64 `json:"series_id"`
		} `json:"series"`
		WantedCount int `json:"wanted_count"`
	}
	mcpDecideOut struct {
		Decided []struct {
			ID int64 `json:"id"`
		} `json:"decided"`
		Failed []struct {
			ID int64 `json:"id"`
		} `json:"failed"`
	}
	mcpSetDownloadOut struct {
		Choice      string `json:"choice"`
		WantedCount int    `json:"wanted_count"`
	}
	mcpIgnoreOut struct {
		Changed  int    `json:"changed"`
		Episodes string `json:"episodes"`
	}
	mcpFixOut struct {
		Done bool `json:"done"`
	}
	mcpSearchOut struct {
		Releases []struct {
			InfoHash string `json:"infohash"`
		} `json:"releases"`
	}
	mcpRunOut struct {
		Accepted bool `json:"accepted"`
		DryRun   bool `json:"dry_run"`
	}
)

func TestMCPActFollowPlanGrabApprove(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent, other := a.session("agent"), a.session("other")

	names := toolNames(t, agent)
	for _, want := range []string{"follow_series", "unfollow_series", "set_series_download", "search_releases",
		"plan_download", "grab", "approve", "reject", "ignore_episode", "fix_match", "run_now"} {
		if !slices.Contains(names, want) {
			t.Errorf("tool %s is not listed: %v", want, names)
		}
	}

	var fo mcpFollowOut
	res := call(t, agent, "follow_series", map[string]any{"anilist_id": 154587, "download": "all_missing"}, &fo)
	if res.IsError || fo.Series.SeriesID != 154587 || fo.WantedCount == 0 {
		t.Fatalf("follow: %+v %s", fo, text(res))
	}
	if !strings.Contains(text(res), "queues releases for approval") {
		t.Errorf("follow text: %s", text(res))
	}

	var plan manual.PlanBody
	res = call(t, agent, "plan_download", map[string]any{"series_id": 154587}, &plan)
	if res.IsError || len(plan.Picks) == 0 || plan.Would != "queue" || plan.PreviewID == "" {
		t.Fatalf("plan: %+v %s", plan, text(res))
	}
	if n := len(a.dl.adds); n != 0 {
		t.Fatalf("planning added %d torrents", n)
	}

	// Another token cannot use the preview.
	if res := call(t, other, "grab", map[string]any{"preview_id": plan.PreviewID}, nil); !res.IsError {
		t.Fatal("a preview of another token was accepted")
	}
	var g manual.GrabBody
	res = call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, &g)
	if res.IsError || len(g.Results) == 0 || g.Results[0].Action != "queued" || g.Results[0].ApprovalID == 0 {
		t.Fatalf("grab: %+v %s", g, text(res))
	}
	if len(a.dl.adds) != 0 {
		t.Fatal("a token's grab in mode approve reached the client")
	}
	// A preview is used once.
	if res := call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, nil); !res.IsError {
		t.Fatal("a preview was used twice")
	}
	id := g.Results[0].ApprovalID
	ap, err := a.st.GetApproval(context.Background(), id)
	if err != nil || ap.CreatedBy != "token:agent" || ap.Status != store.ApprovalPending {
		t.Fatalf("approval %+v %v", ap, err)
	}

	// No self-approval, neither one nor all.
	if res := call(t, agent, "approve", map[string]any{"approval_id": id}, nil); !res.IsError ||
		!strings.Contains(text(res), "has to approve") {
		t.Fatalf("self-approval: %s", text(res))
	}
	var d mcpDecideOut
	call(t, agent, "approve", map[string]any{"all": true}, &d)
	if len(d.Decided) != 0 || len(d.Failed) != 1 || d.Failed[0].ID != id {
		t.Fatalf("approve all by the creator: %+v", d)
	}
	if res := call(t, agent, "reject", map[string]any{"approval_id": id}, nil); !res.IsError {
		t.Fatal("self-rejection")
	}

	res = call(t, other, "approve", map[string]any{"approval_id": id}, &d)
	if res.IsError || len(d.Decided) != 1 || len(a.dl.adds) != 1 {
		t.Fatalf("approve by another token: %+v adds=%d %s", d, len(a.dl.adds), text(res))
	}

	// Every action is in the audit log, via mcp, with the token as actor.
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "tool.", Via: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.Action+"/"+r.Result] = true
		if !strings.HasPrefix(r.Actor, "token:") {
			t.Errorf("actor %q", r.Actor)
		}
	}
	for _, want := range []string{"tool.follow_series/ok", "tool.plan_download/ok", "tool.grab/ok", "tool.grab/error",
		"tool.approve/error", "tool.approve/ok"} {
		if !seen[want] {
			t.Errorf("no audit row %s: %v", want, seen)
		}
	}
}

func TestMCPActGrabChecks(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent := a.session("agent")
	var plan manual.PlanBody
	call(t, agent, "plan_download", map[string]any{"series_id": 154587}, &plan)
	if plan.PreviewID == "" {
		t.Fatal("no preview")
	}
	// The mode changed since the preview: plan again.
	a.cfg.Mode = config.ModeAuto
	if res := call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, nil); !res.IsError ||
		!strings.Contains(text(res), "mode changed") {
		t.Fatalf("grab after a mode change: %s", text(res))
	}
	// In auto the grab adds at once.
	call(t, agent, "plan_download", map[string]any{"series_id": 154587}, &plan)
	var g manual.GrabBody
	call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, &g)
	if len(g.Results) == 0 || g.Results[0].Action != "added" || len(a.dl.adds) != 1 {
		t.Fatalf("grab in auto: %+v", g)
	}
}

func TestMCPActGrabDryRun(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent := a.session("agent")
	a.cfg.Mode = config.ModeDryRun
	var plan manual.PlanBody
	call(t, agent, "plan_download", map[string]any{"series_id": 154587}, &plan)
	if plan.Would != "nothing (dry run)" {
		t.Errorf("plan in a dry run: %+v", plan)
	}
	var g manual.GrabBody
	call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, &g)
	if g.Results[0].Action != "would-add" || len(a.dl.adds) != 0 {
		t.Fatalf("grab in a dry run: %+v", g)
	}
}

func TestMCPActOtherTools(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent := a.session("agent")

	var sd mcpSetDownloadOut
	res := call(t, agent, "set_series_download", map[string]any{"series_id": 130003, "choice": "nothing"}, &sd)
	if res.IsError || sd.Choice != "nothing" || sd.WantedCount != 0 {
		t.Fatalf("set_series_download: %+v %s", sd, text(res))
	}
	if res := call(t, agent, "set_series_download", map[string]any{"series_id": 130003, "choice": "bogus"}, nil); !res.IsError {
		t.Error("a bad choice was accepted")
	}
	call(t, agent, "set_series_download", map[string]any{"series_id": 130003, "choice": "follow"}, nil)

	var ig mcpIgnoreOut
	res = call(t, agent, "ignore_episode", map[string]any{"series_id": 130003, "range": "5-6", "how": "skip"}, &ig)
	if res.IsError || ig.Changed != 2 || ig.Episodes != "5-6" {
		t.Fatalf("ignore_episode: %+v %s", ig, text(res))
	}
	if res := call(t, agent, "ignore_episode", map[string]any{"series_id": 130003, "how": "skip"}, nil); !res.IsError {
		t.Error("ignore_episode without episodes was accepted")
	}

	var fx mcpFixOut
	res = call(t, agent, "fix_match", map[string]any{"series_id": 130003, "problem": "name", "title": "Hitori Bocchi"}, &fx)
	if res.IsError || !fx.Done {
		t.Fatalf("fix_match: %+v %s", fx, text(res))
	}
	if res := call(t, agent, "fix_match", map[string]any{"series_id": 130003, "problem": "release", "prefix": "[Foo] Totally", "other_series_id": 130003}, nil); !res.IsError {
		t.Error("a release fix to the same series was accepted")
	}
	var sr mcpSearchOut
	res = call(t, agent, "search_releases", map[string]any{"series_id": 130003}, &sr)
	if res.IsError || len(sr.Releases) == 0 {
		t.Fatalf("search_releases: %+v %s", sr, text(res))
	}

	var run mcpRunOut
	res = call(t, agent, "run_now", map[string]any{"dry_run": true}, &run)
	if res.IsError || !run.Accepted || !run.DryRun {
		t.Fatalf("run_now: %+v %s", run, text(res))
	}
	a.srv.Wait()
}

// A token's grab through the route is queued too (ADR 0005 §5.1); a person's is added.
func TestAPIGrabQueuedForTokens(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	a.search("")
	a.srv.auth.mode.Store(new(config.AuthPassword)) // mode none ignores the bearer token
	body := `{"infohash":"` + hashEp3 + `"}`
	req, _ := http.NewRequestWithContext(t.Context(), "POST", a.ts.URL+"/api/series/130003/grab", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+a.tokens["agent"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var gb api.GrabBody
	if err := json.NewDecoder(resp.Body).Decode(&gb); err != nil || resp.StatusCode != 200 {
		t.Fatalf("status %d %v", resp.StatusCode, err)
	}
	if gb.Action != "queued" || gb.ApprovalID == 0 || len(a.dl.adds) != 0 {
		t.Fatalf("token grab: %+v", gb)
	}
	a.srv.auth.mode.Store(new(config.AuthNone))
	var person api.GrabBody
	a.do("POST", "/api/series/130003/grab", map[string]string{"infohash": hashEp4}, 200, &person)
	if person.Action != "added" || len(a.dl.adds) != 1 {
		t.Fatalf("person grab: %+v", person)
	}
}

func TestPatchSeriesDownloadChoice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("PATCH", "/api/series/130003", map[string]string{"download": "nothing"}, 200, nil)
	_, own, err := e.srv.seriesGates(context.Background(), 130003)
	if err != nil || gates.SeriesChoiceOf(own) != gates.SeriesNothing {
		t.Fatalf("choice %v %v", own, err)
	}
	e.do("PATCH", "/api/series/130003", map[string]string{"download": "follow"}, 200, nil)
	_, own, _ = e.srv.seriesGates(context.Background(), 130003)
	if gates.SeriesChoiceOf(own) != gates.SeriesFollow {
		t.Fatalf("choice %v", own)
	}
	_ = e.errorOf("PATCH", "/api/series/130003", map[string]string{"download": "bogus"}, 400)
}

// E2E: an act token follows, plans and grabs in mode approve; the item waits in the approval
// queue until a session approves it. A read token can do none of it.
func TestMCPE2EFollowPlanGrabSessionApprove(t *testing.T) {
	t.Parallel()
	a := newActEnv(t)
	agent := a.session("agent")

	rtok, rhash, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), "reader", rhash, store.ScopeRead, testNow); err != nil {
		t.Fatal(err)
	}
	reader, err := httpClientSession(t, a.ts.URL, rtok)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	actTools := []string{"follow_series", "unfollow_series", "set_series_download", "search_releases",
		"plan_download", "grab", "approve", "reject", "ignore_episode", "fix_match", "run_now"}
	listed := toolNames(t, reader)
	for _, n := range actTools {
		if slices.Contains(listed, n) {
			t.Errorf("a read token sees %s", n)
		}
		if res, err := reader.CallTool(context.Background(), &mcp.CallToolParams{Name: n, Arguments: map[string]any{}}); err == nil && !res.IsError {
			t.Errorf("a read token called %s", n)
		}
	}

	// onList reports whether the (fake) AniList list has an entry for 154587.
	fake := a.srv.o.Syncer.Lists[0].Provider.(fakeAccount)
	onList := func() bool {
		t.Helper()
		entries, err := fake.List(context.Background(), animelist.Statuses)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(entries, func(e animelist.Entry) bool { return e.ID.ID == "154587" })
	}
	if onList() {
		t.Fatal("154587 is on the list before the follow")
	}
	var fo mcpFollowOut
	call(t, agent, "follow_series", map[string]any{"anilist_id": 154587, "download": "all_missing"}, &fo)
	if fo.Series.SeriesID != 154587 || fo.WantedCount == 0 {
		t.Fatalf("follow: %+v", fo)
	}
	if !onList() { // written through to the list, not only to the catalog
		t.Fatal("the follow did not reach the list")
	}
	var plan manual.PlanBody
	call(t, agent, "plan_download", map[string]any{"series_id": 154587}, &plan)
	if plan.PreviewID == "" || len(plan.Picks) == 0 {
		t.Fatalf("plan: %+v", plan)
	}
	var g manual.GrabBody
	call(t, agent, "grab", map[string]any{"preview_id": plan.PreviewID}, &g)
	if len(g.Results) == 0 || g.Results[0].ApprovalID == 0 || len(a.dl.adds) != 0 {
		t.Fatalf("grab: %+v adds=%d", g, len(a.dl.adds))
	}
	id := g.Results[0].ApprovalID
	ap, err := a.st.GetApproval(context.Background(), id)
	if err != nil || ap.Status != store.ApprovalPending || ap.CreatedBy != "token:agent" {
		t.Fatalf("queued approval %+v %v", ap, err)
	}

	// The grabbing token cannot approve its own pick (409 over the API, an error over MCP).
	if res := call(t, agent, "approve", map[string]any{"approval_id": id}, nil); !res.IsError {
		t.Fatal("the grabbing token approved its own pick")
	}
	// The session approves; the torrent reaches the fake client.
	a.do("POST", "/api/approvals/"+itoa(id)+"/approve", nil, 200, nil)
	if len(a.dl.adds) != 1 {
		t.Fatalf("adds after approval: %d", len(a.dl.adds))
	}

	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{ActionPrefix: "tool.", Via: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.Result == "ok" && r.Actor == "token:agent" {
			seen[r.Action] = true
		}
	}
	for _, want := range []string{"tool.follow_series", "tool.plan_download", "tool.grab"} {
		if !seen[want] {
			t.Errorf("no audit row %s by token:agent: %v", want, seen)
		}
	}
}
