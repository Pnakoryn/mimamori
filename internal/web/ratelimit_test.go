// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func TestAPIRateLimit(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tok := a.mcpToken("script", store.ScopeRead)
	bearer := header("Authorization", "Bearer "+tok)
	// Reads and writes are not limited (ADR 0006 §8): 200 reads in the same instant pass.
	for range 200 {
		a.want(a.do("GET", "/api/status", "", bearer), 200)
	}
	// An outbound route is: burst 4, then 429. Without a metadata provider the search answers
	// 503, which still draws from the bucket (the limit is checked before the handler).
	for range route.OutboundBurst {
		a.want(a.do("GET", "/api/catalog/search?q=x", "", bearer), 503)
	}
	rec := a.do("GET", "/api/catalog/search?q=x", "", bearer)
	a.want(rec, 429)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	a.want(a.do("GET", "/api/status", "", bearer), 200) // reads go on
	// Another token has its own bucket.
	a.want(a.do("GET", "/api/catalog/search?q=x", "", header("Authorization", "Bearer "+a.mcpToken("other", store.ScopeRead))), 503)
}

func TestTokenLimiterRefills(t *testing.T) {
	t.Parallel()
	var l route.Limiter
	now := testNow
	out := []route.RateClass{route.RateOutbound}
	for range route.OutboundBurst {
		if ok, _, _, _ := l.Allow("t", out, now); !ok {
			t.Fatal("burst refused")
		}
	}
	ok, class, wait, audit := l.Allow("t", out, now)
	if ok || class != route.RateOutbound || wait <= 0 || !audit {
		t.Fatalf("over the burst: %v %v %v %v", ok, class, wait, audit)
	}
	// The second refusal within the minute is not audited again.
	if _, _, _, audit := l.Allow("t", out, now); audit {
		t.Error("second refusal audited")
	}
	// Reads and writes are never refused, also while the outbound bucket is empty.
	for i := range 1000 {
		if ok, _, _, _ := l.Allow("t", []route.RateClass{route.RateUnlimited}, now); !ok {
			t.Fatalf("unlimited call %d refused", i)
		}
	}
	if ok, _, _, _ := l.Allow("t", out, now.Add(wait)); !ok {
		t.Error("not refilled after the wait")
	}
	if ok, _, _, _ := l.Allow("t", nil, now); ok {
		t.Error("no class must be refused")
	}
	if ok, _, _, _ := l.Allow("t", []route.RateClass{0}, now); ok {
		t.Error("the zero class must be refused")
	}
}

func TestRateLimitAudited(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	bearer := header("Authorization", "Bearer "+a.mcpToken("script", store.ScopeRead))
	for range route.OutboundBurst {
		a.want(a.do("GET", "/api/catalog/search?q=x", "", bearer), 503)
	}
	a.want(a.do("GET", "/api/catalog/search?q=x", "", bearer), 429)
	a.want(a.do("GET", "/api/catalog/search?q=x", "", bearer), 429)
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{Actor: "token:script"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range rows {
		if e.Result == "limited" {
			n++
			if e.Detail != "outbound limit" || e.Via != "api" {
				t.Errorf("limited row %+v", e)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d limited rows, want 1 a minute: %+v", n, rows)
	}
}

func TestOutboundRoutesExist(t *testing.T) {
	t.Parallel()
	routes := (&Server{}).routeScopes()
	for p := range outboundRoutes {
		if _, ok := routes[p]; !ok {
			t.Errorf("outboundRoutes names %q, which is not a route", p)
		}
	}
}
