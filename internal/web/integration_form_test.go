// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// integrationEnv is connectionsEnv (MyAnimeList, Transmission, Jellyfin) without a network: the
// test a save runs fails at once.
func integrationEnv(t *testing.T) *adapterEnv {
	a := connectionsEnv(t)
	a.srv.o.HTTP = &http.Client{Transport: offline{}}
	return a
}

func storedSetting(t *testing.T, e *env, key string) string {
	t.Helper()
	b, err := e.srv.effective(t.Context()).SettingJSON(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// panelOf is the card section with the id on the page ("" when there is none).
func panelOf(body, id string) string {
	_, card, ok := strings.Cut(body, `id="`+id+`"`)
	if !ok {
		return ""
	}
	card, _, _ = strings.Cut(card, "</section>")
	return card
}

func TestIntegrationAdd(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	loc := a.post(integrationsPath, url.Values{"kind": {"list"}, "type": {"kitsu"}})
	if !strings.HasPrefix(loc, listsPath+"?") || !strings.HasSuffix(loc, "#c-lists-kitsu") {
		t.Errorf("Location = %s", loc)
	}
	if got := storedSetting(t, a.env, "lists"); !sameJSON(t, got, `[{"type":"myanimelist"},{"type":"kitsu"}]`) {
		t.Errorf("lists = %s", got)
	}
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "settings.integration_add" || !strings.Contains(string(rows[0].Args), `"type":"kitsu"`) {
		t.Errorf("audit rows %+v", rows)
	}
	// The card of the new one is on Lists, with Edit and Remove.
	card := panelOf(a.page("GET", listsPath, nil, 200).Body.String(), "c-lists-kitsu")
	for _, want := range []string{"<summary>Edit</summary>", "Removes Kitsu and its stored credentials; its series stay in the library and are no longer synced from that account after a restart."} {
		if !strings.Contains(card, want) {
			t.Errorf("Kitsu card lacks %q:\n%s", want, card)
		}
	}
}

func TestIntegrationAddNeedsAFreeName(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	before := storedSetting(t, a.env, "lists")
	for _, name := range []string{"", "myanimelist", "Bad-Name"} {
		body := a.page("POST", integrationsPath, url.Values{"kind": {"list"}, "type": {"myanimelist"}, "name": {name},
			"client_id": {leakMark + "-id"}}, 200).Body.String()
		form := panelOf(body, "add-lists-myanimelist")
		if !strings.Contains(form, `name="name" value="`+name+`"`) || !strings.Contains(form, `aria-invalid="true" aria-describedby="err-name"`) ||
			!strings.Contains(body, `<details id="add-lists-myanimelist" open>`) {
			t.Errorf("name %q: the name is not marked in the open form:\n%s", name, form)
		}
		if strings.Contains(body, leakMark) {
			t.Errorf("name %q: the typed credential is echoed", name)
		}
	}
	if got := storedSetting(t, a.env, "lists"); got != before {
		t.Errorf("lists changed: %s", got)
	}
	if _, err := a.vault.Get(t.Context(), "lists.myanimelist.client_id"); err == nil {
		t.Error("a credential was stored")
	}
	// Another name adds a second one.
	a.post(integrationsPath, url.Values{"kind": {"list"}, "type": {"myanimelist"}, "name": {"mal_two"}})
	if got := storedSetting(t, a.env, "lists"); !sameJSON(t, got, `[{"type":"myanimelist"},{"type":"myanimelist","name":"mal_two"}]`) {
		t.Errorf("lists = %s", got)
	}
}

func TestIntegrationEditClient(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	inst := provider.Instance{Kind: provider.KindClient, Type: "transmission", Name: "transmission"}
	secret := provider.SecretName(inst, "password")
	const pw = "pw-" + leakMark
	target := integrationsPath + "/client.transmission"

	// A refused edit: the URL is marked and kept as typed, the password field is empty, nothing
	// is stored.
	before := storedSetting(t, a.env, "client")
	body := a.page("POST", target, url.Values{"url": {"ftp://x"}, "password": {pw}}, 200).Body.String()
	card := panelOf(body, "c-client-transmission")
	if !strings.Contains(card, `name="url" value="ftp://x"`) || !strings.Contains(card, `aria-describedby="err-url"`) {
		t.Errorf("the URL is not kept and marked:\n%s", card)
	}
	if strings.Contains(body, pw) || !strings.Contains(card, `name="password" autocomplete="new-password"`) {
		t.Errorf("the password is echoed or its field is missing:\n%s", card)
	}
	if got := storedSetting(t, a.env, "client"); got != before {
		t.Errorf("client changed: %s", got)
	}
	if _, err := a.vault.Get(t.Context(), secret); err == nil {
		t.Error("the password was stored")
	}

	rec := a.page("POST", target, url.Values{"url": {"http://10.0.0.9:9091/transmission/rpc"}, "password": {pw},
		"path_map_local": {"/data", ""}, "path_map_remote": {"/downloads", ""}}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-client-transmission") {
		t.Errorf("Location = %s", loc)
	}
	if strings.Contains(rec.Body.String(), pw) {
		t.Error("the answer holds the password")
	}
	if got := storedSetting(t, a.env, "client"); !sameJSON(t, got,
		`{"type":"transmission","url":"http://10.0.0.9:9091/transmission/rpc","path_map":[{"local":"/data","remote":"/downloads"}]}`) {
		t.Errorf("client = %s", got)
	}
	if v, err := a.vault.Get(t.Context(), secret); err != nil || v != pw {
		t.Errorf("secret %s = %q, %v", secret, v, err)
	}
	rows, err := a.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(string(r.Args)+r.Detail+r.Target, pw) {
			t.Errorf("audit row holds the password: %+v", r)
		}
	}
	// The client card has no Remove: there is always one client.
	if card := panelOf(a.page("GET", clientPath, nil, 200).Body.String(), "c-client-transmission"); strings.Contains(card, "/remove") {
		t.Errorf("the client card has a Remove:\n%s", card)
	}
}

func TestIntegrationRemove(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	key := "lists.myanimelist.client_id"
	a.post("/settings/credentials/"+key, url.Values{"value": {leakMark + "-id"}})
	if _, err := a.vault.Get(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	a.post(integrationsPath+"/lists.myanimelist/remove", url.Values{})
	if got := storedSetting(t, a.env, "lists"); !sameJSON(t, got, `[]`) {
		t.Errorf("lists = %s", got)
	}
	if _, err := a.vault.Get(t.Context(), key); err == nil {
		t.Error("the credential is still stored")
	}
	// A hand-made instance is not removed here.
	a.page("POST", integrationsPath+"/media_servers.jellyfin/remove", url.Values{}, http.StatusBadRequest)
}

func TestIntegrationRestartNow(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	a.srv.o.Restart = func() {}
	body := mainOf(t, a.page("GET", listsPath, nil, 200).Body.String())
	for _, part := range strings.Split(body, `<section class="panel" id="c-`)[1:] {
		if card, _, _ := strings.Cut(part, "</section>"); strings.Contains(card, "Restart now") {
			t.Errorf("a card has Restart now before a save:\n%s", card)
		}
	}
	if strings.Contains(body, "in a later version") {
		t.Error("Lists still promises a form")
	}
	a.post(integrationsPath, url.Values{"kind": {"list"}, "type": {"kitsu"}})
	card := panelOf(a.page("GET", listsPath, nil, 200).Body.String(), "c-lists-kitsu")
	if card == "" || !strings.Contains(card, "<summary>Restart now</summary>") {
		t.Errorf("no Restart now in the card after the save:\n%s", card)
	}
}

func TestIntegrationRoutesNeedCSRFAndAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	tokens := scopeTokens(t, a)
	form := url.Values{"kind": {"list"}, "type": {"kitsu"}}
	for _, path := range []string{integrationsPath, integrationsPath + "/lists.kitsu", integrationsPath + "/lists.kitsu/remove"} {
		a.want(a.uiPost(path, form, cookie(c)), http.StatusForbidden)
		a.want(a.uiPost(path, form, tokens[store.ScopeAct]), http.StatusForbidden)
	}
	if lists, _ := a.srv.effective(t.Context()).SettingJSON("lists"); strings.Contains(string(lists), "kitsu") {
		t.Errorf("stored: %s", lists)
	}
}
