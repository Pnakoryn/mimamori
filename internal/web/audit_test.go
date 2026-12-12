// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

func auditRows(t *testing.T, a *authEnv) []store.AuditEntry {
	t.Helper()
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func addAuditSeries(t *testing.T, a *authEnv) {
	t.Helper()
	err := a.st.UpsertSeries(context.Background(), store.Series{ID: 777, TitleRomaji: "Bocchi OVA", Format: "OVA",
		AiringStatus: "FINISHED", Episodes: ptr(2), ListStatus: "CURRENT", Monitored: true, UpdatedAt: testNow})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAuditRecordsWrites(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	addAuditSeries(t, a)
	tokens := scopeTokens(t, a)
	cookieV, csrf := a.login()
	session := func(r *http.Request) {
		cookie(cookieV)(r)
		r.Header.Set(csrfHeader, csrf)
	}
	cases := []struct {
		name, method, path, body, action, target, result string
		status                                           int
	}{
		{"patch", "PATCH", "/api/series/777", `{"monitored":false}`, "series.patch", "series:777", "ok", 200},
		{"grab", "POST", "/api/series/777/grab", `{"infohash":"abc"}`, "series.grab", "series:777", "error", 503},
		{"creds", "PATCH", "/api/credentials", `{"qbittorrent_username":"u"}`, "credential.set", "", "ok", 200},
	}
	for _, c := range cases {
		for _, who := range []struct {
			name, actor string
			opt         reqOpt
		}{{"token", "matrix-admin", tokens[store.ScopeAdmin]}, {"session", "admin", session}} {
			before := len(auditRows(t, a))
			a.want(a.do(c.method, c.path, c.body, who.opt), c.status)
			rows := auditRows(t, a)
			if len(rows) != before+1 {
				t.Fatalf("%s/%s: %d rows, want %d", c.name, who.name, len(rows), before+1)
			}
			e := rows[0]
			if e.Via != "api" || e.Action != c.action || e.Target != c.target || e.Result != c.result {
				t.Errorf("%s/%s: row %+v", c.name, who.name, e)
			}
			if e.Actor == "" || (who.name == "session" && e.Actor != "admin") {
				t.Errorf("%s/%s: actor %q", c.name, who.name, e.Actor)
			}
			if c.result == "error" && !strings.Contains(e.Detail, "not available") {
				t.Errorf("%s/%s: detail %q", c.name, who.name, e.Detail)
			}
			if c.result == "ok" && e.Detail != "" {
				t.Errorf("%s/%s: detail %q", c.name, who.name, e.Detail)
			}
		}
	}
	before := len(auditRows(t, a))
	a.want(a.do("GET", "/api/series", "", tokens[store.ScopeRead]), 200)
	if len(auditRows(t, a)) != before {
		t.Error("a read was recorded")
	}
}

func TestAuditDenied(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	addAuditSeries(t, a)
	tokens := scopeTokens(t, a)
	a.want(a.do("POST", "/api/series/777/grab", `{"infohash":"abc"}`, tokens[store.ScopeRead]), 403)
	rows := auditRows(t, a)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1", len(rows))
	}
	if e := rows[0]; e.Result != "denied" || e.Detail != "scope read, needs act" || e.Action != "series.grab" {
		t.Errorf("row %+v", e)
	}
}

func TestAuditNoSecrets(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	const secret = "s3cr3t-value-xyz"
	body := `{"value":"` + secret + `","qbittorrent_url":"` + secret + `","qbittorrent_username":"` + secret +
		`","anilist_client_id":"` + secret + `","password":"` + secret + `"}`
	for _, rt := range (&Server{}).apiRoutes() {
		if !strings.Contains(rt.Pattern, "credentials") {
			continue
		}
		method, path, _ := strings.Cut(rt.Pattern, " ")
		path = strings.NewReplacer("{key}", "qbittorrent_password", "{group}", "qbittorrent").Replace(path)
		a.do(method, path, body, tokens[store.ScopeAdmin])
	}
	rows := auditRows(t, a)
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, e := range rows {
		for _, col := range []string{e.Actor, e.Via, e.Action, e.Target, string(e.Args), e.Result, e.Detail} {
			if strings.Contains(col, secret) {
				t.Errorf("row %+v holds the secret", e)
			}
		}
	}
}

func TestAuditActionsComplete(t *testing.T) {
	t.Parallel()
	allowedDup := map[string]bool{}
	seen := map[string]string{}
	for _, rt := range (&Server{}).apiRoutes() {
		method, _, _ := strings.Cut(rt.Pattern, " ")
		if !slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, method) {
			if rt.Action != "" || rt.Audit != nil {
				t.Errorf("%s: a read has an action", rt.Pattern)
			}
			continue
		}
		if rt.Action == "" {
			t.Errorf("%s: no action", rt.Pattern)
			continue
		}
		if prev, ok := seen[rt.Action]; ok && !allowedDup[rt.Action] {
			t.Errorf("%s and %s share the action %q", prev, rt.Pattern, rt.Action)
		}
		seen[rt.Action] = rt.Pattern
	}
}

// TestAuditTokenLogAndLargeBody: a write made with a token logs one info line without the
// args, a session write logs none; a body over maxBody still gets the handler's own error.
func TestAuditTokenLogAndLargeBody(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	addAuditSeries(t, a)
	tokens := scopeTokens(t, a)
	var logs bytes.Buffer
	a.srv.log = slog.New(slog.NewTextHandler(&logs, nil))

	a.want(a.do("PATCH", "/api/series/777", `{"monitored":false}`, tokens[store.ScopeAdmin]), 200)
	if n := strings.Count(logs.String(), "api token write"); n != 1 || !strings.Contains(logs.String(), "action=series.patch") {
		t.Errorf("token write: %d lines: %s", n, logs.String())
	}
	if strings.Contains(logs.String(), "monitored") {
		t.Errorf("the log line carries the args: %s", logs.String())
	}

	logs.Reset()
	c, csrf := a.login()
	a.want(a.do("PATCH", "/api/series/777", `{"monitored":true}`, cookie(c), header(csrfHeader, csrf)), 200)
	if strings.Contains(logs.String(), "api token write") {
		t.Errorf("a session write was logged as a token write: %s", logs.String())
	}

	big := `{"monitored":true,"x":"` + strings.Repeat("a", route.MaxBody) + `"}`
	rec := a.do("PATCH", "/api/series/777", big, tokens[store.ScopeAdmin])
	a.want(rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "too large") {
		t.Errorf("large body: %s", rec.Body.String())
	}
	if e := auditRows(t, a)[0]; e.Result != "error" || string(e.Args) != "{}" {
		t.Errorf("large body row %+v", e)
	}
}
