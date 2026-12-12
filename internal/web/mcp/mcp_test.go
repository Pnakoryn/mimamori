// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The tests of the catalogue run the Handler without internal/web: a token store, a clock
// and a limiter; no Backend, so only tools that do not need one are called. The tools
// themselves are tested through the Server in internal/web (tool_backend*_test.go).

var testNow = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

// testHash stands in for the token hash of internal/web.
func testHash(token string) string { return "hash:" + token }

type testEnv struct {
	t  *testing.T
	st *store.Store
	ts *httptest.Server
}

// newTestEnv serves the Handler built from the catalogue as it is now.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := Handler(Deps{Version: "test", Enabled: true, Store: st, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return testNow }, Limiter: &route.Limiter{},
		Audit:     func(string, string, string, json.RawMessage, string, string) {},
		HashToken: testHash})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return &testEnv{t: t, st: st, ts: ts}
}

// session connects with a new token of the scope.
func (e *testEnv) session(name string, scope store.Scope) *mcp.ClientSession {
	e.t.Helper()
	tok := "mmr_" + name
	if _, err := e.st.CreateAPIToken(context.Background(), name, testHash(tok), scope, testNow); err != nil {
		e.t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: e.ts.URL + Path,
		HTTPClient: &http.Client{Transport: bearerRT(tok)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

type bearerRT string

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// withMCPTools adds tools to the catalogue for one test.
func withMCPTools(t *testing.T, act []mcpTool, admin []mcpTool) {
	t.Helper()
	oldAct, oldAdmin, oldAll := mcpActTools, mcpAdminTools, mcpTools
	mcpActTools, mcpAdminTools = act, admin
	mcpTools = slices.Concat(mcpReadTools, mcpActTools, mcpAdminTools)
	t.Cleanup(func() { mcpActTools, mcpAdminTools, mcpTools = oldAct, oldAdmin, oldAll })
}

func testTool(name string, scope store.Scope, class route.RateClass) mcpTool {
	return mcpTool{name: name, description: name, scope: scope, class: class,
		annotations: &mcp.ToolAnnotations{ReadOnlyHint: scope == store.ScopeRead},
		register: func(_ *server, srv *mcp.Server, t *mcp.Tool) {
			mcp.AddTool(srv, t, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
				return nil, struct{}{}, nil
			})
		}}
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	return names
}

// readToolNames are the names of the read tools plus extra, sorted.
func readToolNames(extra ...string) []string {
	var names []string
	for _, t := range mcpReadTools {
		names = append(names, t.name)
	}
	names = append(names, extra...)
	slices.Sort(names)
	return names
}

func TestMCPHTTPListsByScope(t *testing.T) {
	withMCPTools(t, []mcpTool{testTool("act_tool", store.ScopeAct, route.RateUnlimited)},
		[]mcpTool{testTool("admin_tool", store.ScopeAdmin, route.RateUnlimited)})
	e := newTestEnv(t)

	for scope, want := range map[store.Scope][]string{
		store.ScopeRead:  readToolNames(),
		store.ScopeAct:   readToolNames("act_tool"),
		store.ScopeAdmin: readToolNames("act_tool", "admin_tool"),
	} {
		cs := e.session("t-"+string(scope), scope)
		if got := toolNames(t, cs); !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", scope, got, want)
		}
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "server_info"})
		if err != nil || res.IsError {
			t.Fatalf("server_info: %v %+v", err, res)
		}
		if m, _ := res.StructuredContent.(map[string]any); m["scope"] != string(scope) {
			t.Errorf("server_info for %s: %v", scope, res.StructuredContent)
		}
	}
}

func TestMCPWrongScopeRefused(t *testing.T) {
	withMCPTools(t, []mcpTool{testTool("act_tool", store.ScopeAct, route.RateUnlimited)}, nil)
	cs := newTestEnv(t).session("reader", store.ScopeRead)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "act_tool"})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("a read token called an act tool: %+v", res)
	}
}

func TestMCPToolRateLimit(t *testing.T) {
	withMCPTools(t, []mcpTool{testTool("outbound", store.ScopeAct, route.RateOutbound)}, nil)
	cs := newTestEnv(t).session("agent", store.ScopeAct)
	for i := 1; i <= route.OutboundBurst+1; i++ {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "outbound"})
		if err != nil {
			t.Fatal(err)
		}
		if limited := res.IsError; limited != (i == route.OutboundBurst+1) {
			t.Errorf("call %d: isError=%v", i, limited)
		}
	}
}
