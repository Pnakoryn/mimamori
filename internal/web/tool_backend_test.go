// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/mcpbridge"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func (a *authEnv) mcpToken(name string, scope store.Scope) string {
	a.t.Helper()
	tok, hash, err := GenerateToken()
	if err != nil {
		a.t.Fatal(err)
	}
	if _, err := a.st.CreateAPIToken(context.Background(), name, hash, scope, a.now); err != nil {
		a.t.Fatal(err)
	}
	return tok
}

type bearerRT string

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b != "" {
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

func httpClientSession(t *testing.T, url, token string) (*mcp.ClientSession, error) {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	return c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: url + "/mcp",
		HTTPClient: &http.Client{Transport: bearerRT(token)}, DisableStandaloneSSE: true}, nil)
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

func TestMCPRequiresBearerInEveryMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{config.AuthPassword, config.AuthNone} {
		a := newAuthEnv(t, func(c *config.Config) { c.Auth.Mode = mode })
		ts := httptest.NewServer(a.srv.Handler())
		post := func(opts ...reqOpt) int {
			req, _ := http.NewRequestWithContext(t.Context(), "POST", ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			for _, o := range opts {
				o(req)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		if got := post(); got != 401 {
			t.Errorf("%s: no token: %d, want 401", mode, got)
		}
		if got := post(header("Authorization", "Bearer mmr_nope")); got != 401 {
			t.Errorf("%s: wrong token: %d, want 401", mode, got)
		}
		if got := post(cookie(&http.Cookie{Name: sessionCookie, Value: "x"})); got != 401 {
			t.Errorf("%s: cookie: %d, want 401", mode, got)
		}
		tok := a.mcpToken("ok", store.ScopeRead)
		if got := post(header("Authorization", "Bearer "+tok)); got != 200 {
			t.Errorf("%s: good token: %d, want 200", mode, got)
		}
		req, _ := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: GET /mcp: %d, want 405", mode, resp.StatusCode)
		}
		ts.Close()
	}
}

func TestMCPOff(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.API.MCP = false })
	tok := a.mcpToken("ok", store.ScopeAdmin)
	a.want(a.do("POST", "/mcp", "{}", header("Authorization", "Bearer "+tok)), 404)
}

func TestMCPBridge(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	ts := httptest.NewServer(a.srv.Handler())
	defer ts.Close()
	tok := a.mcpToken("bridge", store.ScopeRead)

	run := func(token string) (*mcp.ClientSession, <-chan error, error) {
		clientSide, bridgeSide := mcp.NewInMemoryTransports()
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go func() {
			done <- mcpbridge.Run(ctx, mcpbridge.Options{URL: ts.URL, Token: token, Stdio: bridgeSide})
		}()
		c := mcp.NewClient(&mcp.Implementation{Name: "desktop", Version: "0"}, nil)
		cs, err := c.Connect(ctx, clientSide, nil)
		return cs, done, err
	}
	cs, _, err := run(tok)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := httpClientSession(t, ts.URL, a.mcpToken("direct", store.ScopeRead))
	if err != nil {
		t.Fatal(err)
	}
	want := toolNames(t, direct)
	_ = direct.Close()
	if got := toolNames(t, cs); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("through the bridge: %v", got)
	}
	_ = cs.Close()

	if _, _, err := run("mmr_wrong"); err == nil {
		t.Error("the bridge connected with a wrong token")
	}
}
