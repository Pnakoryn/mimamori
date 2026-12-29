// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// mcpToolEnv is an instance with a fake list account and fake catalog, and an MCP session
// per scope.
type mcpToolEnv struct {
	*env
	url string
}

func newMCPToolEnv(t *testing.T) *mcpToolEnv {
	t.Helper()
	e := followEnv(t, "anilist")
	e.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	ts := httptest.NewServer(e.srv.Handler())
	t.Cleanup(ts.Close)
	return &mcpToolEnv{env: e, url: ts.URL}
}

// session connects with a new token of the scope.
func (e *mcpToolEnv) session(name string, scope store.Scope) *mcp.ClientSession {
	e.t.Helper()
	tok, hash, err := GenerateToken()
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.CreateAPIToken(context.Background(), name, hash, scope, testNow); err != nil {
		e.t.Fatal(err)
	}
	cs, err := httpClientSession(e.t, e.url, tok)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call runs a tool and returns its structured content and text; it fails the test on a tool error.
// The SDK decodes numbers as json.Number; decoded again here, they are float64.
func (e *mcpToolEnv) call(cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, string) {
	e.t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		e.t.Fatalf("%s: %v", name, err)
	}
	text := resultText(res)
	if res.IsError {
		e.t.Fatalf("%s: tool error: %s", name, text)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		e.t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		e.t.Fatalf("%s: no structured content: %+v", name, res)
	}
	if text == "" || strings.HasPrefix(text, "{") {
		e.t.Errorf("%s: the text should be a plain sentence, got %q", name, text)
	}
	return m, text
}

// callErr runs a tool that must fail and returns the error text.
func (e *mcpToolEnv) callErr(cs *mcp.ClientSession, name string, args map[string]any) string {
	e.t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if !res.IsError {
		e.t.Fatalf("%s %v: want a tool error, got %+v", name, args, res.StructuredContent)
	}
	return resultText(res)
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func items(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	raw, ok := m["items"].([]any)
	if !ok {
		t.Fatalf("no items in %v", m)
	}
	out := make([]map[string]any, len(raw))
	for i, r := range raw {
		out[i], _ = r.(map[string]any)
	}
	return out
}

func TestMCPGetStatus(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.cfg.AniList.Token = config.Secret(jwtWithExp(testNow.Add(24 * time.Hour))) // the account is connected
	e.approveMode()
	e.queue(2)
	cs := e.session("r", store.ScopeRead)
	m, text := e.call(cs, "get_status", nil)
	if m["version"] != "test" || m["mode"] != "approve" || m["approvals_pending"] != float64(2) {
		t.Errorf("status %v", m)
	}
	if setup, _ := m["setup"].(map[string]any); setup["complete"] != true {
		t.Errorf("setup %v", m["setup"])
	}
	if cf, _ := m["can_follow"].(map[string]any); cf["ok"] != true {
		t.Errorf("can_follow %v", m["can_follow"])
	}
	if h, _ := m["health"].(map[string]any); len(h["failed"].([]any)) != 0 {
		t.Errorf("health %v", h)
	}
	na, _ := m["needs_attention"].([]any)
	if len(na) == 0 || na[0].(map[string]any)["kind"] != "approvals" || na[0].(map[string]any)["count"] != float64(2) {
		t.Errorf("needs_attention %v", na)
	}
	if _, ok := m["next_runs"].(map[string]any)["sync"]; !ok {
		t.Errorf("next_runs %v", m["next_runs"])
	}
	if !strings.Contains(text, "approve") {
		t.Errorf("text %q", text)
	}
}

func TestMCPSearchCatalog(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	// Frieren is not in the library yet.
	if err := e.st.DeleteSeries(context.Background(), 154587); err != nil {
		t.Fatal(err)
	}
	n := 0
	fresh := func() *mcp.ClientSession { n++; return e.session(fmt.Sprintf("r%d", n), store.ScopeRead) } // 3 outbound calls per token
	m, _ := e.call(fresh(), "search_catalog", map[string]any{"query": "frieren"})
	rs := items(t, m)
	if len(rs) != 2 || m["total"] != float64(2) || rs[0]["anilist_id"] != float64(154587) || rs[0]["in_library"] != nil {
		t.Fatalf("search %v", m)
	}
	if rs[0]["title_english"] != "Frieren: Beyond Journey's End" {
		t.Errorf("titles %v", rs[0])
	}
	// Paged.
	m, _ = e.call(fresh(), "search_catalog", map[string]any{"query": "frieren", "limit": 1})
	if len(items(t, m)) != 1 || m["next_cursor"] != "1" {
		t.Fatalf("page 1 %v", m)
	}
	m, _ = e.call(fresh(), "search_catalog", map[string]any{"query": "frieren", "limit": 1, "cursor": "1"})
	if items(t, m)[0]["anilist_id"] != float64(182255) || m["next_cursor"] != nil {
		t.Errorf("page 2 %v", m)
	}
	// A followed show is in the library and followed by the account.
	e.do("POST", "/api/follow", map[string]any{"anilist_id": 154587}, 200, nil)
	m, _ = e.call(fresh(), "search_catalog", map[string]any{"query": "Beyond Journey"})
	r0 := items(t, m)[0]
	if r0["in_library"] != float64(154587) || len(r0["followed_by"].([]any)) != 1 {
		t.Errorf("followed %v", r0)
	}
	if msg := e.callErr(fresh(), "search_catalog", map[string]any{"query": " "}); !strings.Contains(msg, "title") {
		t.Errorf("empty query: %q", msg)
	}
	// The route is the same.
	var viaAPI route.Page[follow.CatalogResult]
	e.do("GET", "/api/catalog/search?q=frieren&limit=1", nil, 200, &viaAPI)
	if len(viaAPI.Items) != 1 || viaAPI.Total != 2 {
		t.Errorf("route %+v", viaAPI)
	}
	e.errorOf("GET", "/api/catalog/search", nil, 400)
}

func TestMCPSearchCatalogIsOutbound(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("r", store.ScopeRead)
	for range route.OutboundBurst {
		e.call(cs, "search_catalog", map[string]any{"query": "frieren"})
	}
	if msg := e.callErr(cs, "search_catalog", map[string]any{"query": "frieren"}); !strings.Contains(msg, "rate limit") {
		t.Errorf("the search over the burst: %q", msg)
	}
	e.call(cs, "get_status", nil) // reads are not limited
}

func TestMCPGetSeries(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("r", store.ScopeRead)
	m, text := e.call(cs, "get_series", map[string]any{"series_id": 130003})
	if m["title"] != "Bocchi the Rock!" || m["monitored"] != true || m["download"] != "follow" {
		t.Errorf("series %v", m)
	}
	by, _ := m["episodes_by_state"].(map[string]any)
	if by["present"] != "1-2" || by["wanted"] != "3-12" {
		t.Errorf("episodes_by_state %v", by)
	}
	if next, _ := m["next"].(string); !strings.Contains(next, "3-12") || !strings.Contains(text, next) {
		t.Errorf("next %q, text %q", next, text)
	}
	if msg := e.callErr(cs, "get_series", map[string]any{"series_id": 999}); !strings.Contains(msg, "not found") {
		t.Errorf("unknown series: %q", msg)
	}
	e.callErr(cs, "get_series", map[string]any{"series_id": 0})
}

func TestMCPListWanted(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "list_wanted", nil)
	var bocchi map[string]any
	for _, it := range items(t, m) {
		if it["series_id"] == float64(130003) {
			bocchi = it
		}
	}
	if bocchi == nil || bocchi["ranges"] != "3-12" || bocchi["episodes"] != float64(10) {
		t.Fatalf("wanted %v", m)
	}
	m, _ = e.call(cs, "list_wanted", map[string]any{"series_id": 130003})
	if m["total"] != float64(1) {
		t.Errorf("one series: %v", m)
	}
	m, _ = e.call(cs, "list_wanted", map[string]any{"limit": 1})
	if len(items(t, m)) != 1 {
		t.Errorf("limit: %v", m)
	}
	e.callErr(cs, "list_wanted", map[string]any{"series_id": 999})
	var viaAPI route.Page[wanted.Item]
	e.do("GET", "/api/wanted?series=130003", nil, 200, &viaAPI)
	if len(viaAPI.Items) != 1 || viaAPI.Items[0].Ranges != "3-12" {
		t.Errorf("route %+v", viaAPI)
	}
}

func TestMCPListDownloads(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	for i, h := range []string{"aa", "bb", "cc"} {
		st := store.DownloadDownloading
		if i == 0 {
			st = store.DownloadCompleted
		}
		if err := e.st.UpsertDownload(ctx, store.Download{InfoHash: h, SeriesID: ptr(int64(130003)), EpFrom: ptr(i + 3),
			EpTo: ptr(i + 3), State: st, AddedAt: testNow.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "list_downloads", map[string]any{"limit": 2})
	ds := items(t, m)
	if m["total"] != float64(3) || len(ds) != 2 || ds[0]["episodes"] != "5" || ds[0]["series"] != "Bocchi the Rock!" || m["next_cursor"] != "2" {
		t.Fatalf("downloads %v", m)
	}
	m, _ = e.call(cs, "list_downloads", map[string]any{"state": "completed"})
	if m["total"] != float64(1) {
		t.Errorf("state filter: %v", m)
	}
	m, _ = e.call(cs, "list_downloads", map[string]any{"state": "removed"})
	if m["total"] != float64(0) || len(items(t, m)) != 0 {
		t.Errorf("empty: %v", m)
	}
}

func TestMCPListApprovals(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.approveMode()
	e.queue(3)
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "list_approvals", map[string]any{"limit": 2})
	as := items(t, m)
	if m["total"] != float64(3) || len(as) != 2 || m["next_cursor"] != "2" {
		t.Fatalf("approvals %v", m)
	}
	if as[0]["series"] != "Bocchi the Rock!" || as[0]["episodes"] != "3" || len(as[0]["reasons"].([]any)) != 2 || as[0]["status"] != "pending" {
		t.Errorf("approval %v", as[0])
	}
	m, _ = e.call(cs, "list_approvals", map[string]any{"status": "rejected"})
	if m["total"] != float64(0) {
		t.Errorf("rejected: %v", m)
	}
	e.callErr(cs, "list_approvals", map[string]any{"status": "bogus"})
}

func TestMCPGetCalendar(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	sr, err := e.st.GetSeries(ctx, 154587)
	if err != nil {
		t.Fatal(err)
	}
	sr.NextAiringAt = ptr(testNow.Add(48 * time.Hour))
	if err := e.st.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "get_calendar", nil)
	var found map[string]any
	for _, it := range items(t, m) {
		if it["series_id"] == float64(154587) && it["episode"] == float64(5) {
			found = it
		}
	}
	if found == nil || found["source"] != "airs" || found["state"] != "upcoming" || found["date"] != testNow.Add(48*time.Hour).UTC().Format(time.DateOnly) {
		t.Fatalf("calendar %v", m)
	}
	// An explicit window; one that is too long is refused.
	day := testNow.UTC().Format(time.DateOnly)
	m, _ = e.call(cs, "get_calendar", map[string]any{"from": day, "to": day})
	if m["total"] != float64(0) {
		t.Errorf("a day without episodes: %v", m)
	}
	if msg := e.callErr(cs, "get_calendar", map[string]any{"from": "2026-01-01", "to": "2026-06-01"}); !strings.Contains(msg, "6 weeks") {
		t.Errorf("long window: %q", msg)
	}
	e.callErr(cs, "get_calendar", map[string]any{"from": "yesterday"})
	e.errorOf("GET", "/api/calendar?from=2026-01-01&to=2026-06-01", nil, 400)
	var viaAPI route.Page[ledger.CalendarItem]
	e.do("GET", "/api/calendar", nil, 200, &viaAPI)
	if viaAPI.Total == 0 {
		t.Errorf("route %+v", viaAPI)
	}
}

func TestMCPExplain(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	run, _ := e.st.StartRun(ctx, "run", false, testNow)
	if err := e.st.UpsertRelease(ctx, store.Release{InfoHash: "aa", Source: "nyaa", Title: "[Grp] Bocchi 03"}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetReleaseMatch(ctx, "aa", store.ReleaseMatch{SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3)}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SaveDecisions(ctx, []store.Decision{
		{RunID: run, InfoHash: "aa", SeriesID: ptr(int64(130003)), Verdict: store.VerdictRejected, Reasons: []string{"below the minimum resolution"}},
	}); err != nil {
		t.Fatal(err)
	}
	cs := e.session("r", store.ScopeRead)
	m, text := e.call(cs, "explain", map[string]any{"series_id": 130003, "episode": 3})
	// The release by its info hash: the title is the uploader's and stays in decisions.
	if !strings.Contains(text, "wanted") || !strings.Contains(text, "rejected: aa") || strings.Contains(text, "Bocchi 03") {
		t.Errorf("text %q", text)
	}
	ds, _ := m["decisions"].([]any)
	if len(ds) != 1 || ds[0].(map[string]any)["verdict"] != "rejected" || ds[0].(map[string]any)["release"] != "[Grp] Bocchi 03" {
		t.Errorf("decisions %v", m["decisions"])
	}
	// An episode already in the library is not wanted, and has no decision to cite.
	_, text = e.call(cs, "explain", map[string]any{"series_id": 154587, "episode": 1})
	if !strings.Contains(text, "No decision") {
		t.Errorf("no decision: %q", text)
	}
	_, text = e.call(cs, "explain", map[string]any{"series_id": 130003, "episode": 1})
	if !strings.Contains(text, "It is on disk") {
		t.Errorf("present episode: %q", text)
	}
	// By release: another series' decision is not shown.
	m, _ = e.call(cs, "explain", map[string]any{"series_id": 130003, "infohash": "AA"})
	if ds, _ := m["decisions"].([]any); len(ds) != 1 {
		t.Errorf("by infohash %v", m["decisions"])
	}
	m, _ = e.call(cs, "explain", map[string]any{"series_id": 154587, "infohash": "aa"})
	if ds, _ := m["decisions"].([]any); len(ds) != 0 {
		t.Errorf("other series %v", m["decisions"])
	}
	e.callErr(cs, "explain", map[string]any{"series_id": 999})
	var viaAPI ledger.Explanation
	e.do("GET", "/api/explain?series=130003&episode=3", nil, 200, &viaAPI)
	if viaAPI.Series != "Bocchi the Rock!" || len(viaAPI.Decisions) != 1 {
		t.Errorf("route %+v", viaAPI)
	}
	e.errorOf("GET", "/api/explain", nil, 400)
}

func TestMCPGetSettings(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	e.cfg.QBittorrent.URL = "http://qbit.internal:8080"
	cs := e.session("r", store.ScopeRead)
	m, _ := e.call(cs, "get_settings", nil)
	if m["mode"] != "dry_run" || m["download_preset"] == "" || m["quality_preset"] == "" {
		t.Errorf("settings %v", m)
	}
	raw, _ := json.Marshal(m)
	for _, bad := range []string{"http://", "https://", "qbit.internal", "password", "token\":\""} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("settings leak %q: %s", bad, raw)
		}
	}
	conns, _ := m["connections"].([]any)
	if len(conns) == 0 {
		t.Fatalf("no connections: %s", raw)
	}
}

func TestMCPResources(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	ctx := context.Background()
	for _, a := range []store.AuditEntry{
		{At: testNow, Actor: "token:alice", Via: "mcp", Action: "tool.follow_series", Result: "ok"},
		{At: testNow, Actor: "token:bob", Via: "api", Action: "series.patch", Target: "series:1", Result: "ok"},
		{At: testNow, Actor: "admin", Via: "ui", Action: "settings.set", Result: "ok"},
	} {
		if err := e.st.RecordAudit(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	read := func(cs *mcp.ClientSession, uri string) (string, string) {
		t.Helper()
		res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(res.Contents) != 1 {
			t.Fatalf("read %s: %v %+v", uri, err, res)
		}
		return res.Contents[0].Text, res.Contents[0].MIMEType
	}
	alice := e.session("alice", store.ScopeRead)
	lr, err := alice.ListResources(ctx, nil)
	if err != nil || len(lr.Resources) != 3 {
		t.Fatalf("resources %v %+v", err, lr)
	}
	text, mime := read(alice, "mimamori://docs/options")
	if mime != "text/markdown" || !strings.Contains(text, "mode") {
		t.Errorf("options: %s %.80q", mime, text)
	}
	text, mime = read(alice, "mimamori://settings")
	var settings map[string]any
	if mime != "application/json" || json.Unmarshal([]byte(text), &settings) != nil || settings["mode"] != "dry_run" {
		t.Errorf("settings: %s %s", mime, text)
	}
	actors := func(cs *mcp.ClientSession) []string {
		text, _ := read(cs, "mimamori://activity")
		var out struct{ Entries []struct{ Actor string } }
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		var as []string
		for _, en := range out.Entries {
			as = append(as, en.Actor)
		}
		return as
	}
	if got := actors(alice); len(got) != 1 || got[0] != "token:alice" {
		t.Errorf("a read token sees only its own activity: %v", got)
	}
	if got := actors(e.session("root", store.ScopeAdmin)); len(got) != 3 {
		t.Errorf("an admin token sees everyone's: %v", got)
	}
	if _, err := alice.ReadResource(ctx, &mcp.ReadResourceParams{URI: "mimamori://nothing"}); err == nil {
		t.Error("an unknown resource was read")
	}
}

func TestMCPReadToolsBounded(t *testing.T) {
	t.Parallel()
	e := newMCPToolEnv(t)
	cs := e.session("r", store.ScopeRead)
	for _, tool := range []string{"search_catalog", "list_wanted", "list_downloads", "list_approvals", "get_calendar"} {
		cs := e.session("b-"+tool, store.ScopeRead)
		args := map[string]any{"limit": 101}
		if tool == "search_catalog" {
			args["query"] = "frieren"
		}
		if msg := e.callErr(cs, tool, args); !strings.Contains(msg, "limit") {
			t.Errorf("%s with limit 101: %q", tool, msg)
		}
	}
	e.callErr(cs, "list_wanted", map[string]any{"cursor": "999"})
	e.callErr(cs, "list_wanted", map[string]any{"cursor": "x"})
}
