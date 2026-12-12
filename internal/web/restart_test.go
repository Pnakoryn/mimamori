// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestRestart(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	tokens := scopeTokens(t, a)
	calls := 0
	stored := a.cfg.Listen
	a.srv.o.Restart = func() { calls++ }
	a.srv.o.StoredListen = func() (string, error) { return stored, nil }

	a.want(a.do("POST", "/api/restart", "", tokens[store.ScopeRead]), 403)
	if calls != 0 {
		t.Fatal("restart ran for a read token")
	}

	a.want(a.do("POST", "/api/restart", "", tokens[store.ScopeAdmin]), 202)
	if calls != 1 {
		t.Fatalf("Restart called %d times, want 1", calls)
	}
	var found bool
	for _, e := range auditRows(t, a) {
		found = found || (e.Action == "service.restart" && e.Result == "ok")
	}
	if !found {
		t.Error("no service.restart audit row")
	}

	// A new listen that is free is accepted.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := ln.Addr().String()
	_ = ln.Close()
	stored = free
	a.want(a.do("POST", "/api/restart", "", tokens[store.ScopeAdmin]), 202)

	// A new listen on the port in force is not probed: this process holds that port, and
	// another host or spelling of it binds after the restart.
	held, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	_, port, _ := net.SplitHostPort(held.Addr().String())
	a.srv.o.Config.Listen = held.Addr().String()
	for _, spelling := range []string{"0.0.0.0:" + port, ":" + port} {
		stored = spelling
		calls = 0
		a.want(a.do("POST", "/api/restart", "", tokens[store.ScopeAdmin]), 202)
		if calls != 1 {
			t.Errorf("%s: Restart called %d times, want 1", spelling, calls)
		}
	}

	// One that is taken answers 400 and nothing restarts.
	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	stored = busy.Addr().String()
	calls = 0
	a.want(a.do("POST", "/api/restart", "", tokens[store.ScopeAdmin]), 400)
	if calls != 0 {
		t.Error("Restart called although the new listen cannot be bound")
	}
}

func TestRestartNamesCoverEveryKey(t *testing.T) {
	t.Parallel()
	for _, k := range restartKeys() {
		if restartNames[k] == "" {
			t.Errorf("restart setting %q has no name in restartNames", k)
		}
	}
	for k := range restartNames {
		if !slices.Contains(restartKeys(), k) {
			t.Errorf("restartNames names %q, which never waits for a restart", k)
		}
	}
}

func TestRestartSentence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pending []string
		want    string
	}{
		{nil, ""},
		{[]string{"backup.enabled"}, "Backup schedule applies after a restart."},
		{[]string{"backup.enabled", "backup.interval"}, "Backup schedule applies after a restart."},
		{[]string{"backup.enabled", "sources", "media_servers"}, "Backup schedule and 2 more changes apply after a restart."},
		{[]string{"sources", "unknown.key"}, "Release sources and 1 more change apply after a restart."},
		{[]string{"unknown.key"}, "1 other setting applies after a restart."},
		{[]string{"a", "b"}, "2 other settings apply after a restart."},
	} {
		if got := restartSentence(c.pending); got != c.want {
			t.Errorf("restartSentence(%v) = %q, want %q", c.pending, got, c.want)
		}
	}
}

func TestPendingRestart(t *testing.T) {
	t.Parallel()
	started := config.Defaults()
	started.Listen = "0.0.0.0:8085"
	eff := started
	if got := pendingRestart(&started, &eff, "0.0.0.0:8085"); len(got) != 0 {
		t.Fatalf("equal configs: pending %v, want none", got)
	}
	if got := pendingRestart(&started, &eff, ""); len(got) != 0 {
		t.Fatalf("unknown stored listen: pending %v, want none", got)
	}
	if err := eff.SetSettingJSON("nyaa.base_url", json.RawMessage(`"https://mirror.example"`)); err != nil {
		t.Fatal(err)
	}
	if got := pendingRestart(&started, &eff, "0.0.0.0:8086"); !slices.Equal(got, []string{"listen", "nyaa.base_url"}) {
		t.Fatalf("pending %v, want [listen nyaa.base_url]", got)
	}
	// A setting that applies without a restart is not listed.
	eff2 := started
	if err := eff2.SetSettingJSON("mode", json.RawMessage(`"auto"`)); err != nil {
		t.Fatal(err)
	}
	if got := pendingRestart(&started, &eff2, started.Listen); len(got) != 0 {
		t.Fatalf("mode listed as pending: %v", got)
	}
}

// settingsPages are the pages that show the Settings tabs.
var settingsPages = []string{"/settings", "/settings/downloads", "/settings/gates",
	"/settings/quality", "/groups", "/rules", "/settings/system", "/settings/library"}

// sectionOf is the <section> of body with the id (empty when there is none).
func sectionOf(body, id string) string {
	i := strings.Index(body, `<section class="panel" id="`+id+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</section>")
	if j < 0 {
		return body[i:]
	}
	return body[i : i+j]
}

// noticeOf is the restart notice of body (empty when there is none).
func noticeOf(body string) string {
	i := strings.Index(body, `id="restart-notice"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</details>\n</div>")
	if j < 0 {
		return body[i:]
	}
	return body[i : i+j]
}

func TestRestartNotice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Restart = func() {}
	e.srv.o.StoredListen = func() (string, error) { return e.cfg.Listen, nil }
	script := `/static/restart.js` + e.srv.assetSuffix()

	for _, p := range settingsPages {
		body := mainOf(t, e.page("GET", p, nil, 200).Body.String())
		if strings.Contains(body, "restart-notice") || strings.Contains(body, "Restart now") {
			t.Errorf("%s: notice without a pending restart", p)
		}
	}
	adv := e.page("GET", "/settings/system", nil, 200).Body.String()
	if strings.Count(adv, "/static/restart.js") != 1 || !strings.Contains(adv, script) {
		t.Errorf("Advanced loads restart.js %d times, want once as %s", strings.Count(adv, "/static/restart.js"), script)
	}

	if err := e.st.SetSettingJSON(context.Background(), "backup.enabled", true); err != nil {
		t.Fatal(err)
	}
	for _, p := range settingsPages {
		body := e.page("GET", p, nil, 200).Body.String()
		if n := strings.Count(body, `id="restart-notice"`); n != 1 {
			t.Errorf("%s: %d notices, want 1", p, n)
			continue
		}
		notice := noticeOf(body)
		if !strings.Contains(body, `<div class="alert info" id="restart-notice">`) {
			t.Errorf("%s: notice is not an info alert:\n%s", p, notice)
		}
		if !strings.Contains(notice, "Backup schedule applies after a restart.") || !strings.Contains(notice, "Restart the service") {
			t.Errorf("%s: notice wrong:\n%s", p, notice)
		}
		for _, key := range []string{"media_servers", "backup.enabled", "sources,"} {
			if strings.Contains(notice, key) {
				t.Errorf("%s: notice shows the key %q", p, key)
			}
		}
		if strings.Contains(notice, "primary") || strings.Contains(notice, "danger") {
			t.Errorf("%s: notice has a primary or danger control:\n%s", p, notice)
		}
		if n := strings.Count(body, "/static/restart.js"); n != 1 || !strings.Contains(body, script) {
			t.Errorf("%s: restart.js referenced %d times, want once as %s", p, n, script)
		}
	}

	server := sectionOf(e.page("GET", "/settings/system", nil, 200).Body.String(), "server")
	if server == "" || !strings.Contains(server, "<summary>Restart</summary>") {
		t.Fatalf("Server panel lacks its Restart:\n%s", server)
	}
	if strings.Contains(server, "bad") || strings.Contains(server, "primary") {
		t.Errorf("Server panel has a bad element or a primary button:\n%s", server)
	}
	// Library with a Jellyfin card: the notice holds the only restart form, none is in the card.
	jf := []map[string]any{{"type": "jellyfin", "name": "jellyfin", "url": "http://10.0.0.60:8096"}}
	if err := e.st.SetSettingJSON(context.Background(), "media_servers", jf); err != nil {
		t.Fatal(err)
	}
	conn := e.page("GET", "/settings/library", nil, 200).Body.String()
	if !strings.Contains(conn, `action="/settings/connections/jellyfin#`) {
		t.Fatal("no Jellyfin card on Library")
	}
	if n := strings.Count(conn, `action="/api/restart"`); n != 1 {
		t.Errorf("Connections has %d restart forms, want 1 (the notice's)", n)
	}
	if !strings.Contains(noticeOf(conn), "Media server and 1 more change apply after a restart.") {
		t.Errorf("notice with two changes wrong:\n%s", noticeOf(conn))
	}

	e.page("GET", "/static/restart.js", nil, 200)
	js := readUI(t, "static/restart.js") // the source: the copy sent is minified
	for _, want := range []string{"/healthz", "60000", "1000", "/api/restart"} {
		if !strings.Contains(js, want) {
			t.Errorf("restart.js lacks %q", want)
		}
	}
}

// TestRestartSentenceFollowsTheClient: a separate download client goes on during a restart; the
// built-in one runs inside the service and stops with it.
func TestRestartSentenceFollowsTheClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Restart = func() {}
	server := sectionOf(e.page("GET", "/settings/system", nil, 200).Body.String(), "server")
	if !strings.Contains(server, "downloads in the download client go on.") || strings.Contains(server, "pause") {
		t.Errorf("qBittorrent: restart sentence wrong:\n%s", server)
	}
	e.srv.o.Config.Client = map[string]any{"type": "embedded"}
	server = sectionOf(e.page("GET", "/settings/system", nil, 200).Body.String(), "server")
	if !strings.Contains(server, "downloads in the built-in client pause until it is back.") || strings.Contains(server, "go on") {
		t.Errorf("embedded: restart sentence wrong:\n%s", server)
	}
}
