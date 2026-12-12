// SPDX-License-Identifier: GPL-3.0-or-later

package route

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// TestScopeAllowedFailsClosed: sessions, mode none and a token of sufficient scope
// pass; no principal, an unknown kind and a token of a lower or zero scope get 403 and a
// denied row.
func TestScopeAllowedFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		p    *Principal
		want bool
	}{
		{"no principal", nil, false},
		{"bogus via", &Principal{Via: "bogus", Scope: store.ScopeAdmin}, false},
		{"zero via", &Principal{Scope: store.ScopeAdmin}, false},
		{"session", &Principal{Via: "session", User: "admin", Scope: store.ScopeAdmin}, true},
		{"mode none", &Principal{Via: "none", Scope: store.ScopeAdmin}, true},
		{"token act", &Principal{Via: "token", User: "token:t", Scope: store.ScopeAct}, true},
		{"token admin", &Principal{Via: "token", User: "token:t", Scope: store.ScopeAdmin}, true},
		{"token read", &Principal{Via: "token", User: "token:t", Scope: store.ScopeRead}, false},
		{"token zero scope", &Principal{Via: "token", User: "token:t"}, false},
	}
	for _, c := range cases {
		var denied []string
		g := &Guard{Record: func(_ *http.Request, _, _ string, _ json.RawMessage, result, _ string) {
			denied = append(denied, result)
		}}
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/api/x", nil)
		if c.p != nil {
			r = r.WithContext(WithPrincipal(r.Context(), c.p))
		}
		w := httptest.NewRecorder()
		got := g.ScopeAllowed(w, r, "POST /api/x", store.ScopeAct)
		if got != c.want {
			t.Errorf("%s: ScopeAllowed = %v, want %v", c.name, got, c.want)
		}
		if c.want {
			if len(denied) != 0 || w.Code != http.StatusOK {
				t.Errorf("%s: allowed, but status %d and rows %v", c.name, w.Code, denied)
			}
			continue
		}
		if w.Code != http.StatusForbidden || len(denied) != 1 || denied[0] != "denied" {
			t.Errorf("%s: status %d, rows %v; want 403 and one denied row", c.name, w.Code, denied)
		}
	}
}
