// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// runningDownload records a download of Bocchi (newEnv's series 130003), episode 3, in state.
func runningDownload(t *testing.T, st *store.Store, hash string, state store.DownloadState) {
	t.Helper()
	if err := st.UpsertDownload(context.Background(), store.Download{InfoHash: hash, SeriesID: ptr(int64(130003)),
		EpFrom: ptr(3), EpTo: ptr(3), State: state, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
}

// wantBusy checks a refusal: the sentence in an alert, the series of the download and a link
// to the Downloads page.
func wantBusy(t *testing.T, body, sentence string) {
	t.Helper()
	for _, want := range []string{`role="alert">`, sentence, "Wait until they finish or remove them on the Downloads page, then switch.",
		`href="/downloads"`, `href="/series/130003"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, mainOf(t, body))
		}
	}
}

func TestClientSwitchByAddRefusedWhileDownloading(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	a.srv.o.Restart = func() {}
	runningDownload(t, a.st, "aa", store.DownloadDownloading)
	before := storedSetting(t, a.env, "client")
	form := url.Values{"kind": {"client"}, "type": {"deluge"}, "url": {"http://10.0.0.50:8112"}}

	body := a.page("POST", integrationsPath, form, http.StatusOK).Body.String()
	wantBusy(t, body, "1 download is still running in Transmission.")
	if got := storedSetting(t, a.env, "client"); got != before {
		t.Errorf("client changed: %s", got)
	}

	// Done, the same add switches.
	runningDownload(t, a.st, "aa", store.DownloadCompleted)
	loc := a.post(integrationsPath, form)
	if !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-client-deluge") {
		t.Errorf("Location = %s", loc)
	}
	if got := storedSetting(t, a.env, "client"); !sameJSON(t, got, `{"type":"deluge","url":"http://10.0.0.50:8112"}`) {
		t.Errorf("client = %s", got)
	}
	if card := panelOf(a.page("GET", clientPath, nil, 200).Body.String(), "c-client-deluge"); !strings.Contains(card, "Restart now") {
		t.Errorf("the Deluge card has no Restart now:\n%s", card)
	}
}

func TestClientEditInForceNotRefused(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	runningDownload(t, a.st, "aa", store.DownloadDownloading)
	a.post(integrationsPath+"/client.transmission", url.Values{"url": {"http://10.0.0.9:9091/transmission/rpc"}})
	if got := storedSetting(t, a.env, "client"); !sameJSON(t, got, `{"type":"transmission","url":"http://10.0.0.9:9091/transmission/rpc"}`) {
		t.Errorf("client = %s", got)
	}
}

func TestClientSwitchForm(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	page := mainOf(t, a.page("GET", clientPath, nil, 200).Body.String())
	for _, want := range []string{"Adding a client replaces Transmission. This is refused while downloads are running in it, so nothing is lost or downloaded twice.",
		`<button type="submit">Switch to qBittorrent</button>`, `<button type="submit">Switch to the built-in client</button>`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	before := storedSetting(t, a.env, "client")
	for i, state := range []store.DownloadState{store.DownloadQueued, store.DownloadStalled} {
		hash := []string{"q1", "s1"}[i]
		runningDownload(t, a.st, hash, state)
		body := a.page("POST", clientSwitchPath, url.Values{"client": {"embedded"}}, http.StatusOK).Body.String()
		wantBusy(t, body, "1 download is still running in Transmission.")
		if got := storedSetting(t, a.env, "client"); got != before {
			t.Errorf("%s: client changed: %s", state, got)
		}
		runningDownload(t, a.st, hash, store.DownloadRemoved)
	}
	// Two at once are counted.
	runningDownload(t, a.st, "d1", store.DownloadQueued)
	runningDownload(t, a.st, "d2", store.DownloadStalled)
	wantBusy(t, a.page("POST", clientSwitchPath, url.Values{"client": {"embedded"}}, http.StatusOK).Body.String(),
		"2 downloads are still running in Transmission.")
	runningDownload(t, a.st, "d1", store.DownloadFailed)
	runningDownload(t, a.st, "d2", store.DownloadCompleted)

	a.page("POST", clientSwitchPath, url.Values{"client": {"nosuch"}}, http.StatusBadRequest)

	loc := a.post(clientSwitchPath, url.Values{"client": {"embedded"}})
	if !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-client-embedded") {
		t.Errorf("Location = %s", loc)
	}
	if got := storedSetting(t, a.env, "client"); !sameJSON(t, got, `{"type":"embedded"}`) {
		t.Errorf("client = %s", got)
	}
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "settings.client_switch" || !strings.Contains(string(rows[0].Args), `"client":"embedded"`) {
		t.Errorf("audit rows %+v", rows)
	}
	// And to qBittorrent: `client` is null, its section is the client.
	if loc := a.post(clientSwitchPath, url.Values{"client": {"qbittorrent"}}); !strings.HasSuffix(loc, "#c-qbittorrent") {
		t.Errorf("Location = %s", loc)
	}
	if c := a.srv.effective(t.Context()).Client; c != nil {
		t.Errorf("client = %+v", c)
	}
}

func TestClientSwitchWizardRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	runningDownload(t, e.st, "aa", store.DownloadDownloading)
	loc := e.post("/setup/3", url.Values{"client": {"embedded"}})
	if wizardStep(loc) != "3" {
		t.Errorf("Location = %s", loc)
	}
	if c := e.srv.effective(t.Context()).Client; c != nil {
		t.Errorf("client stored: %+v", c)
	}
	if body := e.page("GET", loc, nil, 200).Body.String(); !strings.Contains(body, "1 download is still running in qBittorrent. Wait until they finish") {
		t.Errorf("step 3 lacks the refusal:\n%s", mainOf(t, body))
	}
}

func TestClientSwitchToolRefused(t *testing.T) {
	t.Parallel()
	m := newAdminMCP(t)
	if err := m.a.st.UpsertDownload(context.Background(), store.Download{InfoHash: "aa", State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	out, isErr := m.call("add_connection", map[string]any{"group": "deluge", "settings": map[string]any{"url": "http://10.0.0.50:8112"}})
	if !isErr || !strings.Contains(out, "1 download is still running in qBittorrent.") {
		t.Errorf("add_connection: %s", out)
	}
	if c := m.a.srv.effective(t.Context()).Client; c != nil {
		t.Errorf("client stored: %+v", c)
	}
}

func TestClientSwitchNeedsCSRFAndAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	tokens := scopeTokens(t, a)
	form := url.Values{"client": {"embedded"}}
	a.want(a.uiPost(clientSwitchPath, form, cookie(c)), http.StatusForbidden)
	a.want(a.uiPost(clientSwitchPath, form, tokens[store.ScopeAct]), http.StatusForbidden)
	if cl := a.srv.effective(t.Context()).Client; cl != nil {
		t.Errorf("client stored: %+v", cl)
	}
}
