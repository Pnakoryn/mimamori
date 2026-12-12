// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// outboundRoutes are the /api routes that reach outside systems.
var outboundRoutes = map[string]bool{
	"POST /api/series/{id}/search":       true,
	"POST /api/series/{id}/plan":         true,
	"POST /api/runs":                     true,
	"POST /api/follow":                   true,
	"POST /api/credentials/test/{group}": true,
	"POST /api/debug/plan":               true,
	"POST /api/debug/canary":             true,
	"GET /api/doctor":                    true,
	"GET /api/catalog/search":            true,
}

// apiRateClasses are the buckets a routed /api request draws from: outbound routes are
// limited, every other route is not (ADR 0006 §8). A library scan (POST /api/runs with
// kind scan) reaches nothing outside and is not limited.
func apiRateClasses(pattern string, r *http.Request) []route.RateClass {
	if !outboundRoutes[pattern] || pattern == "POST /api/runs" && scanRun(r) {
		return []route.RateClass{route.RateUnlimited}
	}
	return []route.RateClass{route.RateOutbound}
}

// scanRun reports whether r starts a library scan. A body that does not decode is not a
// scan: it draws from the outbound bucket like any run (fail closed).
func scanRun(r *http.Request) bool {
	var b struct {
		Kind orchestrator.Kind `json:"kind"`
	}
	return json.Unmarshal(route.BufferBody(r), &b) == nil && b.Kind == orchestrator.KindScan
}
