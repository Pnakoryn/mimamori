package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestRouteTableHandlers: the route table is the only place a route is written. No pattern
// is listed twice, every entry has a handler, and the mux serves every entry.
func TestRouteTableHandlers(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	seen := map[string]bool{}
	for _, rt := range a.srv.apiRoutes() {
		if seen[rt.Pattern] {
			t.Errorf("%s: listed twice", rt.Pattern)
		}
		seen[rt.Pattern] = true
		if rt.Fn == nil {
			t.Errorf("%s: no handler", rt.Pattern)
			continue
		}
		method, path, _ := strings.Cut(rt.Pattern, " ")
		path = strings.NewReplacer("{id}", "1", "{action}", "x", "{namespace}", "n",
			"{external_id}", "e", "{name}", "n", "{key}", "k", "{group}", "g").Replace(path)
		rec := a.do(method, path, "", func(r *http.Request) { r.AddCookie(c) })
		if rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "no such endpoint") {
			t.Errorf("%s: the mux does not serve it", rt.Pattern)
		}
	}
}
