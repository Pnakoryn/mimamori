// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The debug API (docs/adr/0006-simple-to-run.md §8): four routes under /api/debug, always served.

func TestDebugEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("GET", "/api/debug/plan", nil, 200, nil)
	e.do("GET", "/api/debug/decisions?series=130003", nil, 200, nil)
	e.do("POST", "/api/debug/plan", nil, 202, nil)
	e.srv.Wait()
	e.errorOf("POST", "/api/debug/canary", map[string]any{}, 400) // the handler ran: it rejects an empty request
	e.errorOf("GET", "/api/debug/nothing", nil, 404)
}

// The debug routes are served with admin scope only.
func TestDebugEndpointsNeedAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	if rec := a.do("POST", "/api/debug/canary", "{}", tokens[store.ScopeAdmin]); rec.Code != http.StatusBadRequest {
		t.Errorf("admin: %d %s, want 400 (the handler ran)", rec.Code, rec.Body.String())
	}
	if rec := a.do("POST", "/api/debug/canary", "{}", tokens[store.ScopeRead]); rec.Code != http.StatusForbidden {
		t.Errorf("read: %d %s, want 403", rec.Code, rec.Body.String())
	}
}

func TestDebugEndpointsNeedAuthentication(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.cfg.Auth.Mode = "password"
	e.srv = New(e.srv.o)
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/api/debug/plan", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/debug/plan without credentials = %d", rec.Code)
	}
}

// debugAuthEnv is newAuthEnv, set up, with a runner and a download client, so the debug
// writes succeed.
func debugAuthEnv(t *testing.T) *authEnv {
	a := newAuthEnv(t, func(c *config.Config) { c.LibraryRoot = t.TempDir() })
	if err := a.st.SetSettingJSON(t.Context(), setup.Setting, testNow); err != nil {
		t.Fatal(err)
	}
	a.srv = New(Options{Config: a.cfg, Store: a.st, Runner: &fakeRunner{}, Now: func() time.Time { return a.now },
		Client: &memClient{torrents: map[string]client.Torrent{}},
		Canary: dispatch.CanaryOptions{Wait: 200 * time.Millisecond, Poll: time.Millisecond}})
	t.Cleanup(a.srv.Wait)
	return a
}

// TestDebugWritesAudited: a token's successful debug write leaves one "ok" row with
// the token and the action; a read token is refused with a "denied" row.
func TestDebugWritesAudited(t *testing.T) {
	t.Parallel()
	a := debugAuthEnv(t)
	tokens := scopeTokens(t, a)
	cases := []struct{ path, body, action string }{
		{"/api/debug/plan", "", "debug.plan"},
		{"/api/debug/canary", `{"test_torrent":true}`, "debug.canary"},
	}
	for _, c := range cases {
		before := len(auditRows(t, a))
		rec := a.do("POST", c.path, c.body, tokens[store.ScopeAdmin])
		a.srv.Wait()
		if rec.Code >= 300 {
			t.Fatalf("POST %s: %d %s", c.path, rec.Code, rec.Body)
		}
		rows := auditRows(t, a)
		if len(rows) != before+1 {
			t.Fatalf("POST %s: %d rows, want %d", c.path, len(rows), before+1)
		}
		if e := rows[0]; e.Via != "api" || e.Action != c.action || e.Result != "ok" || e.Actor != "token:matrix-admin" {
			t.Errorf("POST %s: row %+v", c.path, e)
		}

		before = len(auditRows(t, a))
		a.want(a.do("POST", c.path, c.body, tokens[store.ScopeRead]), http.StatusForbidden)
		rows = auditRows(t, a)
		if len(rows) != before+1 {
			t.Fatalf("POST %s with a read token: %d rows, want %d", c.path, len(rows), before+1)
		}
		if e := rows[0]; e.Action != c.action || e.Result != "denied" || e.Actor != "token:matrix-read" {
			t.Errorf("POST %s with a read token: row %+v", c.path, e)
		}
	}
}

// TestDebugWritesRateLimited: the debug writes draw from the token's outbound bucket.
func TestDebugWritesRateLimited(t *testing.T) {
	t.Parallel()
	a := debugAuthEnv(t)
	bearer := header("Authorization", "Bearer "+a.mcpToken("script", store.ScopeAct))
	for range route.OutboundBurst {
		a.want(a.do("POST", "/api/debug/plan", "", bearer), http.StatusAccepted)
		a.srv.Wait()
	}
	rec := a.do("POST", "/api/debug/plan", "", bearer)
	a.want(rec, http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
}
