// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The debug API (docs/API.md, "Debug endpoints"; docs/adr/0004-ui-tiers.md §3): endpoints
// that explain engine internals or run an operator test against outside systems. They are
// served under /api/debug/ (admin scope).

const debugPrefix = "/api/debug/"

// debugRoutes are the endpoints of the debug API: method, path below /api/debug, scope,
// audit action of a write (as in the /api route table), handler.
var debugRoutes = []struct {
	method, path string
	need         store.Scope
	action       string
	fn           func(*Server) func(http.ResponseWriter, *http.Request) error
}{
	{"GET", "plan", store.ScopeRead, "", func(s *Server) func(http.ResponseWriter, *http.Request) error { return s.getPlan }},
	{"POST", "plan", store.ScopeAct, "debug.plan", func(s *Server) func(http.ResponseWriter, *http.Request) error { return s.postPlan }},
	{"GET", "decisions", store.ScopeRead, "", func(s *Server) func(http.ResponseWriter, *http.Request) error { return s.decisions }},
	{"POST", "canary", store.ScopeAdmin, "debug.canary", func(s *Server) func(http.ResponseWriter, *http.Request) error { return s.postCanary }},
}

// debugAction is the audit action of the debug route pattern; "" when it has none.
func debugAction(pattern string) string {
	for _, d := range debugRoutes {
		if pattern == d.method+" "+debugPrefix+d.path {
			return d.action
		}
	}
	return ""
}

// registerDebug adds the debug endpoints to the mux, each behind the same scope, rate limit
// and audit chain as the /api routes.
func (s *Server) registerDebug(mux *http.ServeMux, g *route.Guard) {
	for _, d := range debugRoutes {
		pattern := d.method + " " + debugPrefix + d.path
		rt := route.Route{Pattern: pattern, Need: d.need, Action: d.action, Fn: d.fn(s)}
		mux.Handle(pattern, route.Chain(g.Handle(rt.Fn), g.Scope(rt), g.RateLimit(rt), g.Audit(rt)))
	}
	// Anything else below /api/debug/ is unknown: scope and rate limit, nothing to audit.
	unknown := route.Route{Pattern: debugPrefix, Need: store.ScopeRead}
	mux.Handle(debugPrefix, route.Chain(g.Handle(func(http.ResponseWriter, *http.Request) error {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "no such endpoint"}
	}), g.Scope(unknown), g.RateLimit(unknown)))
}
