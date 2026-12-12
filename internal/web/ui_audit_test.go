// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// uiPost posts a form as a logged-in session.
func (a *authEnv) uiPost(path string, form url.Values, who ...reqOpt) *httptest.ResponseRecorder {
	opts := append([]reqOpt{header("Content-Type", "application/x-www-form-urlencoded")}, who...)
	return a.do("POST", path, form.Encode(), opts...)
}

func uiSession(a *authEnv) reqOpt {
	c, csrf := a.login()
	return func(r *http.Request) {
		cookie(c)(r)
		r.Header.Set(csrfHeader, csrf)
	}
}

func uiDiagnosticsEnv(t *testing.T) *authEnv {
	a := newAuthEnv(t, nil)
	vault, err := secrets.New(a.st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a.srv.o.Secrets = vault
	return a
}

func TestUIAuditRecordsWrites(t *testing.T) {
	t.Parallel()
	a := uiDiagnosticsEnv(t)
	addAuditSeries(t, a)
	sess := uiSession(a)
	cases := []struct {
		name, path, action, target, result string
		form                               url.Values
	}{
		{"series", "/series/777/monitor", "series.patch", "series:777", "ok", url.Values{"monitored": {"1"}}},
		{"settings", "/settings", "settings.save", "", "ok", url.Values{}},
		{"credential", "/settings/credentials/qbittorrent_password", "credential.set", "credential:qbittorrent_password", "ok", url.Values{"value": {"x"}}},
		{"failing", "/series/99999/monitor", "series.patch", "series:99999", "error", url.Values{"monitored": {"1"}}},
	}
	for _, c := range cases {
		before := len(auditRows(t, a))
		rec := a.uiPost(c.path, c.form, sess)
		if c.result == "ok" && rec.Code >= 400 && c.name != "settings" {
			t.Fatalf("%s: status %d: %s", c.name, rec.Code, rec.Body.String())
		}
		rows := auditRows(t, a)
		if len(rows) != before+1 {
			t.Fatalf("%s: %d rows, want %d", c.name, len(rows), before+1)
		}
		// the credential store also writes its own row (via empty); the newest is ours
		e := rows[0]
		if e.Via != "ui" || e.Action != c.action || e.Target != c.target || e.Actor != "admin" {
			t.Errorf("%s: row %+v", c.name, e)
		}
		if c.name != "settings" && e.Result != c.result {
			t.Errorf("%s: result %q, want %q (%+v)", c.name, e.Result, c.result, e)
		}
		if c.result == "error" && e.Detail == "" {
			t.Errorf("%s: no detail", c.name)
		}
	}
	before := len(auditRows(t, a))
	a.do("GET", "/series/777", "", sess)
	if len(auditRows(t, a)) != before {
		t.Error("a page GET was recorded")
	}
}

func TestUIAuditDenied(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	addAuditSeries(t, a)
	tokens := scopeTokens(t, a)
	a.want(a.uiPost("/series/777/monitor", url.Values{"monitored": {"1"}}, tokens[store.ScopeAct]), 403)
	rows := auditRows(t, a)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1", len(rows))
	}
	if e := rows[0]; e.Result != "denied" || e.Via != "ui" || e.Action != "series.patch" ||
		e.Detail != "scope act, needs admin" || e.Actor != "token:matrix-act" {
		t.Errorf("row %+v", e)
	}
}

func TestUIAuditNoSecrets(t *testing.T) {
	t.Parallel()
	a := uiDiagnosticsEnv(t)
	sess := uiSession(a)
	// The AniList forms check a token with AniList: a fake, never the real site.
	fake := newFakeAniList(t)
	a.srv.o.AniListURL, a.srv.o.AniListTokenURL = fake.srv.URL+"/graphql", fake.srv.URL+"/token"
	const secret = "s3cr3t-value-xyz"
	form := url.Values{}
	for _, f := range []string{"value", "qbittorrent_url", "qbittorrent_username", "anilist_client_id", "password", "token",
		"code", "base_url", "return", "name", "scope", "current_password", "password_again"} {
		form.Set(f, secret)
	}
	n := 0
	for _, p := range a.srv.uiPatterns {
		method, path, _ := strings.Cut(p, " ")
		// Every form that takes a secret: credentials, connections, the AniList token,
		// the login, the setup wizard (admin password, client credentials) and the password change.
		secretForm := slices.ContainsFunc([]string{"credential", "connections", "anilist", "/login", "/setup", "/password"},
			func(k string) bool { return strings.Contains(path, k) })
		if method != "POST" || !secretForm {
			continue
		}
		n++
		path = strings.NewReplacer("{key}", "qbittorrent_password", "{group}", "qbittorrent", "{step}", "1").Replace(path)
		f := form
		if p == "POST "+integrationsPath || strings.HasPrefix(path, connectionsPath+"/jellyfin") {
			// The new integration's name is what its audit row records, not a secret; so
			// is the name of the Jellyfin entry a Jellyfin form edits or removes.
			f = maps.Clone(form)
			f.Set("name", "second")
		}
		a.uiPost(path, f, sess)
	}
	if n == 0 {
		t.Fatal("no credential routes")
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

func TestUIAuditActionsComplete(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	a.srv.Handler()
	registered := map[string]bool{}
	for _, p := range a.srv.uiPatterns {
		method, _, _ := strings.Cut(p, " ")
		if !slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, method) {
			continue
		}
		registered[p] = true
		if _, ok := uiActions[p]; !ok {
			t.Errorf("%s has no uiActions entry", p)
		}
	}
	for p := range uiActions {
		if !registered[p] {
			t.Errorf("uiActions has a stale entry %q", p)
		}
	}
}

func TestAuditLinkApproval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.approveMode()
	e.queue(2)
	cfg := *e.cfg
	cfg.Auth.Mode = config.AuthPassword
	cfg.BaseURL = "https://anime.lan"
	srv := New(Options{Config: &cfg, Store: e.st, Client: e.dl, Version: "test", Now: func() time.Time { return testNow }})
	t.Cleanup(srv.Wait)
	ctx := context.Background()
	links := &approval.Links{Store: e.st, BaseURL: cfg.BaseURL, Now: func() time.Time { return testNow }}
	as, _ := e.st.ListApprovals(ctx, 0, store.ApprovalPending)
	yes, _, err := links.ForEntries(ctx, as[:1])
	if err != nil {
		t.Fatal(err)
	}
	if rec := rawRequest(srv, "POST", strings.TrimPrefix(yes, cfg.BaseURL)); rec.Code != 200 {
		t.Fatalf("link: %d", rec.Code)
	}
	rows, err := e.st.ListAudit(ctx, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1: %+v", len(rows), rows)
	}
	if r := rows[0]; r.Actor != "link" || r.Via != "link" || r.Action != "approval.approve" ||
		r.Target != approvalTarget([]int64{as[0].ID}) || r.Result != "ok" {
		t.Errorf("row %+v", r)
	}
}
