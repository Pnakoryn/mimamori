// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/settings"
)

func jellyfinCardForm() url.Values {
	return url.Values{
		"url": {"http://jf.lan:8096"}, "user": {"alice"},
		"local": {"/mnt/anime", ""}, "remote": {"/media/anime", ""},
	}
}

func storedMediaServers(t *testing.T, e *env) string {
	t.Helper()
	b, err := e.srv.effective(t.Context()).SettingJSON("media_servers")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatalf("%q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(a, b)
}

func TestJellyfinCardAddFormWhenNoServer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/library", nil, 200).Body.String()
	if !strings.Contains(body, "Add Jellyfin") || !strings.Contains(body, `action="/settings/connections/jellyfin`) {
		t.Errorf("no Add Jellyfin form:\n%s", body)
	}
}

func storeMediaServers(t *testing.T, e *env, raw string) {
	t.Helper()
	if _, err := settings.Store(t.Context(), e.srv.o.Store, e.srv.o.Config, map[string]json.RawMessage{"media_servers": json.RawMessage(raw)}); err != nil {
		t.Fatal(err)
	}
}

func TestJellyfinCardOtherName(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	storeMediaServers(t, e, `[{"type":"jellyfin","name":"home","url":"http://h:8096"}]`)
	page := mainOf(t, e.page("GET", "/settings/library", nil, 200).Body.String())
	for _, w := range []string{`id="c-media-servers-home"`, `value="http://h:8096"`, `name="name" value="home"`, ">Remove Jellyfin</button>"} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %q:\n%s", w, page)
		}
	}
	if strings.Contains(page, "Add Jellyfin") {
		t.Errorf("Add Jellyfin shown with a Jellyfin entry:\n%s", page)
	}
	f := jellyfinCardForm()
	f.Set("name", "home")
	body := mainOf(t, e.page("POST", "/settings/connections/jellyfin", f, 200).Body.String())
	want := `[{"name":"home","path_map":[{"local":"/mnt/anime","remote":"/media/anime"}],"type":"jellyfin","url":"http://jf.lan:8096","user":"alice"}]`
	if got := storedMediaServers(t, e); !sameJSON(t, got, want) {
		t.Errorf("media_servers = %s, want %s", got, want)
	}
	for _, w := range []string{`id="c-media-servers-home"`, `value="http://jf.lan:8096"`, "<summary>All checks</summary>", "Applies after a restart"} {
		if !strings.Contains(body, w) {
			t.Errorf("answer lacks %q:\n%s", w, body)
		}
	}
	f.Set("name", "nope")
	e.page("POST", "/settings/connections/jellyfin", f, 400)
	e.page("POST", "/settings/connections/jellyfin/remove", url.Values{"name": {"nope"}}, 400)
	if got := storedMediaServers(t, e); !sameJSON(t, got, want) {
		t.Errorf("media_servers changed by an unknown name: %s", got)
	}
}

func TestJellyfinCardRemoveOtherName(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	storeMediaServers(t, e, `[{"type":"jellyfin","name":"home","url":"http://h:8096"}]`)
	if err := e.srv.setSecret(t.Context(), "media_servers.home.api_key", "k"); err != nil {
		t.Fatal(err)
	}
	rec := e.page("POST", "/settings/connections/jellyfin/remove", url.Values{"name": {"home"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/settings/library?") || !strings.HasSuffix(loc, "#media-server") {
		t.Errorf("remove redirects to %q", loc)
	}
	if got := storedMediaServers(t, e); got != "[]" {
		t.Errorf("media_servers = %s", got)
	}
	if v, _ := e.srv.o.Secrets.Get(t.Context(), "media_servers.home.api_key"); v != "" {
		t.Error("API key still stored")
	}
}

func TestJellyfinCardTwoEntries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	office := `{"type":"jellyfin","name":"office","url":"http://o:8096","enabled":false}`
	storeMediaServers(t, e, `[{"type":"jellyfin","name":"home","url":"http://h:8096"},`+office+`]`)
	page := mainOf(t, e.page("GET", "/settings/library", nil, 200).Body.String())
	for _, id := range []string{"home", "office"} {
		i := strings.Index(page, `id="c-media-servers-`+id+`"`)
		if i < 0 {
			t.Fatalf("no card %s:\n%s", id, page)
		}
		card := page[i:]
		if j := strings.Index(card[1:], `<section class="panel"`); j >= 0 {
			card = card[:j+1]
		}
		want := `value="http://` + id[:1] + `:8096"`
		if !strings.Contains(card, want) || !strings.Contains(card, `name="name" value="`+id+`"`) {
			t.Errorf("card %s lacks its form (%s):\n%s", id, want, card)
		}
	}
	f := jellyfinCardForm()
	f.Set("name", "home")
	e.page("POST", "/settings/connections/jellyfin", f, 200)
	home := `{"name":"home","path_map":[{"local":"/mnt/anime","remote":"/media/anime"}],"type":"jellyfin","url":"http://jf.lan:8096","user":"alice"}`
	if got, want := storedMediaServers(t, e), `[`+home+`,`+office+`]`; !sameJSON(t, got, want) {
		t.Errorf("after saving home: media_servers = %s, want %s", got, want)
	}
	e.page("POST", "/settings/connections/jellyfin/remove", url.Values{"name": {"office"}}, 303)
	if got, want := storedMediaServers(t, e), `[`+home+`]`; !sameJSON(t, got, want) {
		t.Errorf("after removing office: media_servers = %s, want %s", got, want)
	}
}

func TestJellyfinCardSaveKeepsEnabled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw := json.RawMessage(`[{"type":"jellyfin","name":"jellyfin","url":"http://h:8096","enabled":false}]`)
	if _, err := settings.Store(t.Context(), e.srv.o.Store, e.srv.o.Config, map[string]json.RawMessage{"media_servers": raw}); err != nil {
		t.Fatal(err)
	}
	e.page("POST", "/settings/connections/jellyfin", jellyfinCardForm(), 200)
	want := `[{"name":"jellyfin","path_map":[{"local":"/mnt/anime","remote":"/media/anime"}],"type":"jellyfin","url":"http://jf.lan:8096","user":"alice","enabled":false}]`
	if got := storedMediaServers(t, e); !sameJSON(t, got, want) {
		t.Errorf("media_servers = %s, want %s", got, want)
	}
}

func TestJellyfinCardSave(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("POST", "/settings/connections/jellyfin", jellyfinCardForm(), 200).Body.String()
	want := `[{"name":"jellyfin","path_map":[{"local":"/mnt/anime","remote":"/media/anime"}],"type":"jellyfin","url":"http://jf.lan:8096","user":"alice"}]`
	if got := storedMediaServers(t, e); !sameJSON(t, got, want) {
		t.Errorf("media_servers = %s, want %s", got, want)
	}
	if !strings.Contains(body, "Applies after a restart") {
		t.Errorf("no restart note:\n%s", body)
	}
	if !strings.Contains(body, "<summary>All checks</summary>") {
		t.Error("no test result rendered")
	}
	if strings.Contains(body, "Add Jellyfin") || !strings.Contains(body, "Remove Jellyfin") {
		t.Errorf("page after the first save is stale:\n%s", body)
	}
	page := e.page("GET", "/settings/library", nil, 200).Body.String()
	for _, w := range []string{`value="http://jf.lan:8096"`, `value="alice"`, `value="/media/anime"`, `<details class="danger"><summary>Remove Jellyfin`, `>Remove Jellyfin</button>`} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

func TestJellyfinCardRejectsInvalid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mut      func(url.Values)
		errID    string
		keepText string
	}{
		"scheme":   {func(f url.Values) { f.Set("url", "ftp://x") }, `id="err-url"`, `value="ftp://x"`},
		"userinfo": {func(f url.Values) { f.Set("url", "http://bob:hunter2@jf.lan:8096") }, `id="err-url"`, `must not hold a user name`},
		"no url":   {func(f url.Values) { f.Set("url", "") }, `id="err-url"`, `value="alice"`},
		"half row": {func(f url.Values) { f.Set("remote", "") }, `id="err-path_map"`, `value="/mnt/anime"`},
		"relative": {func(f url.Values) { f.Set("local", "mnt") }, `id="err-path_map"`, `value="mnt"`},
	} {
		e := newEnv(t)
		f := jellyfinCardForm()
		tc.mut(f)
		body := e.page("POST", "/settings/connections/jellyfin", f, 200).Body.String()
		if !strings.Contains(body, tc.errID) || !strings.Contains(body, tc.keepText) {
			t.Errorf("%s: want %s and %s in:\n%s", name, tc.errID, tc.keepText, body)
		}
		if got := storedMediaServers(t, e); got != "null" && got != "[]" {
			t.Errorf("%s: stored %s", name, got)
		}
	}
}

func TestJellyfinCardRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.page("POST", "/settings/connections/jellyfin", jellyfinCardForm(), 200)
	if err := e.srv.setSecret(t.Context(), "media_servers.jellyfin.api_key", "k"); err != nil {
		t.Fatal(err)
	}
	rec := e.page("POST", "/settings/connections/jellyfin/remove", url.Values{}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/settings/library?") || !strings.HasSuffix(loc, "#media-server") {
		t.Errorf("remove redirects to %q, want the Library page's Jellyfin card", loc)
	}
	if got := storedMediaServers(t, e); got != "[]" {
		t.Errorf("media_servers = %s", got)
	}
	if v, _ := e.srv.o.Secrets.Get(t.Context(), "media_servers.jellyfin.api_key"); v != "" {
		t.Error("API key still stored")
	}
}
