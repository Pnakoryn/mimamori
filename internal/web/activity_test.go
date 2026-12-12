// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

func addAudit(t *testing.T, a *authEnv, at time.Time, actor, via, action string) {
	t.Helper()
	err := a.st.RecordAudit(context.Background(), store.AuditEntry{At: at, Actor: actor, Via: via,
		Action: action, Target: "series:1", Result: "ok"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAuditAPI(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	admin := tokens[store.ScopeAdmin]
	for i := range 600 {
		addAudit(t, a, a.now.Add(-time.Duration(i)*time.Minute), "token:bot", "api", fmt.Sprintf("act.%d", i))
	}
	addAudit(t, a, a.now.Add(time.Hour), "admin", "ui", "newest")
	get := func(q string) []api.AuditEntry {
		t.Helper()
		rec := a.do("GET", "/api/audit"+q, "", admin)
		a.want(rec, 200)
		var out []api.AuditEntry
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	rows := get("")
	if len(rows) != 50 || rows[0].Action != "newest" {
		t.Errorf("default: %d rows, first %+v", len(rows), rows[0])
	}
	if n := len(get("?limit=100000")); n != 500 {
		t.Errorf("limit cap: %d rows", n)
	}
	if n := len(get("?limit=3")); n != 3 {
		t.Errorf("limit=3: %d rows", n)
	}
	if rows := get("?actor=admin"); len(rows) != 1 || rows[0].Via != "ui" {
		t.Errorf("actor: %+v", rows)
	}
	if n := len(get("?via=api&limit=500")); n != 500 {
		t.Errorf("via: %d rows", n)
	}
	since := url.QueryEscape(a.now.Add(-5 * time.Minute).Format(time.RFC3339))
	if n := len(get("?since=" + since)); n != 7 { // newest + minutes 0..5
		t.Errorf("since: %d rows", n)
	}
	// before pages back from an ID; the args come along.
	if next := get(fmt.Sprintf("?limit=2&before=%d", rows[0].ID)); len(next) != 2 || next[0].ID != rows[1].ID || string(next[0].Args) != "{}" {
		t.Errorf("before: %+v", next)
	}
	a.want(a.do("GET", "/api/audit?since=yesterday", "", admin), 400)
	a.want(a.do("GET", "/api/audit?limit=x", "", admin), 400)
	a.want(a.do("GET", "/api/audit", "", tokens[store.ScopeAct]), 403)
	a.want(a.do("GET", "/api/audit", "", tokens[store.ScopeRead]), 403)
}

func TestActivityPage(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	addAudit(t, a, a.now, "token:bot", "api", "series.patch")
	addAudit(t, a, a.now, "admin", "ui", "rule.create")
	cookieV, _ := a.login()
	rec := a.do("GET", "/diagnostics/activity", "", cookie(cookieV))
	a.want(rec, 200)
	if b := rec.Body.String(); !strings.Contains(b, "series.patch") || !strings.Contains(b, "rule.create") {
		t.Errorf("rows missing: %s", b)
	}
	// Long ids and keys break inside the cell instead of widening the table past the page.
	if b := rec.Body.String(); !strings.Contains(b, `<table class="stack-sm wraps">`) {
		t.Errorf("the activity table should let its cells wrap: %s", b)
	}
	rec = a.do("GET", "/diagnostics/activity?actor=token:bot", "", cookie(cookieV))
	a.want(rec, 200)
	if b := rec.Body.String(); !strings.Contains(b, "series.patch") || strings.Contains(b, "rule.create") {
		t.Errorf("actor filter: %s", b)
	}
	rec = a.do("GET", "/diagnostics/activity?via=ui", "", cookie(cookieV))
	if b := rec.Body.String(); strings.Contains(b, "series.patch") || !strings.Contains(b, "rule.create") {
		t.Errorf("via filter: %s", b)
	}
	tokens := scopeTokens(t, a)
	for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
		a.want(a.do("GET", "/diagnostics/activity", "", tokens[sc]), 403)
	}

	// 50 a page: with 51 token:bot rows the first page links to an older one that keeps
	// the filter and holds the remaining (oldest) row.
	for i := range 50 {
		addAudit(t, a, a.now, "token:bot", "api", fmt.Sprintf("page.action%02d", i))
	}
	b := a.do("GET", "/diagnostics/activity?actor=token:bot", "", cookie(cookieV)).Body.String()
	if strings.Count(b, `data-label="Action"`) != 50 || strings.Contains(b, ">series.patch<") {
		t.Errorf("first page: %d rows", strings.Count(b, `data-label="Action"`))
	}
	older := regexp.MustCompile(`href="/diagnostics/activity\?([^"]+)">Older`).FindStringSubmatch(b)
	if older == nil {
		t.Fatalf("no link to older entries: %s", b)
	}
	q, _ := url.ParseQuery(html.UnescapeString(older[1]))
	if q.Get("actor") != "token:bot" || q.Get("before") == "" {
		t.Errorf("older link %q", older[1])
	}
	b = a.do("GET", "/diagnostics/activity?"+q.Encode(), "", cookie(cookieV)).Body.String()
	if strings.Count(b, `data-label="Action"`) != 1 || !strings.Contains(b, ">series.patch<") || strings.Contains(b, ">Older") {
		t.Errorf("second page: %s", b)
	}
}

func TestActivityPageAgentActions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.quiet()
	record := func(at time.Time, actor, via, action string) {
		t.Helper()
		err := e.st.RecordAudit(context.Background(), store.AuditEntry{At: at, Actor: actor, Via: via, Action: action, Result: "ok"})
		if err != nil {
			t.Fatal(err)
		}
	}
	record(testNow.Add(-48*time.Hour), "token:old", "api", "old.action")
	record(testNow.Add(-time.Minute), "admin", "ui", "session.action")
	record(testNow.Add(-time.Hour), "token:bot", "api", "series.patch")
	b := e.page("GET", "/diagnostics/activity?actor=token:bot", nil, 200).Body.String()
	if !strings.Contains(b, "series.patch") {
		t.Error("token action not shown")
	}
	if strings.Contains(b, "session.action") || strings.Contains(b, "old.action") {
		t.Error("other actor listed")
	}
	if b := e.dashboard(); strings.Contains(b, "series.patch") || strings.Contains(b, `id="agent-actions"`) {
		t.Error("agent actions still on the dashboard")
	}
}
