// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// checkedStatuses are the values of the checked "statuses" boxes in body.
func checkedStatuses(body string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<input type="checkbox" name="statuses" value="([A-Z]+)"( checked)?>`).FindAllStringSubmatch(body, -1) {
		if m[2] != "" {
			out = append(out, m[1])
		}
	}
	return out
}

func TestListsPage(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	full := a.page("GET", "/settings/lists", nil, 200).Body.String()
	body := mainOf(t, full)
	for _, want := range []string{"<h1>Lists</h1>", `<a href="/settings/lists" aria-current="page">Lists</a>`, `id="c-anilist"`,
		`id="list-statuses"`, "Series to watch for", `name="progress" value="min" checked`} {
		if !strings.Contains(body, want) {
			t.Errorf("Lists lacks %q", want)
		}
	}
	if !strings.Contains(full, "/static/unsaved.js") {
		t.Error("Lists does not load unsaved.js")
	}
	if n := strings.Count(body, `name="statuses"`); n != 6 {
		t.Errorf("%d status boxes, want 6", n)
	}
	if got := checkedStatuses(body); !slices.Equal(got, []string{"CURRENT", "REPEATING", "PLANNING"}) {
		t.Errorf("checked %v", got)
	}
	overview := mainOf(t, a.page("GET", "/settings", nil, 200).Body.String())
	for _, not := range []string{`id="lists"`, `id="c-anilist"`, `id="list-statuses"`} {
		if strings.Contains(overview, not) {
			t.Errorf("Overview still has %q", not)
		}
	}
}

func TestListsSave(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	rec := e.page("POST", "/settings/lists", url.Values{"statuses": {"CURRENT", "PAUSED"}, "progress": {"max"}}, http.StatusSeeOther)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Path != "/settings/lists" || loc.Fragment != "list-statuses" || loc.Query().Get("msg") != "Saved. It applies to the next sync." {
		t.Errorf("redirect %q", rec.Header().Get("Location"))
	}
	eff := e.srv.effective(ctx)
	if !slices.Equal(eff.AniList.Statuses, []string{"CURRENT", "PAUSED"}) || eff.Household.Progress != "max" {
		t.Errorf("effective statuses %v, progress %q", eff.AniList.Statuses, eff.Household.Progress)
	}
	body := e.page("GET", "/settings/lists", nil, 200).Body.String()
	if got := checkedStatuses(body); !slices.Equal(got, []string{"CURRENT", "PAUSED"}) || !strings.Contains(body, `value="max" checked`) {
		t.Errorf("page shows %v", got)
	}
}

func TestListsSaveRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		form  url.Values
		field string
		echo  []string
	}{
		"no status":      {url.Values{"progress": {"max"}}, "statuses", []string{`value="max" checked`}},
		"unknown status": {url.Values{"statuses": {"WATCHING"}, "progress": {"min"}}, "statuses", []string{`value="min" checked`}},
		"unknown progress": {url.Values{"statuses": {"PAUSED", "DROPPED"}, "progress": {"avg"}}, "progress",
			[]string{`value="PAUSED" checked`, `value="DROPPED" checked`}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			body := e.page("POST", "/settings/lists", c.form, http.StatusOK).Body.String()
			wantFieldError(t, body, c.field)
			wantEchoed(t, body, c.echo...)
			if name == "no status" && !strings.Contains(body, "Choose at least one status.") {
				t.Error("no message at the boxes")
			}
			if name != "unknown status" && strings.Contains(body, `value="CURRENT" checked`) {
				t.Error("shows the stored statuses instead of the sent ones")
			}
			eff := e.srv.effective(context.Background())
			if !slices.Equal(eff.AniList.Statuses, []string{"CURRENT", "REPEATING", "PLANNING"}) || eff.Household.Progress != "" {
				t.Errorf("stored statuses %v, progress %q", eff.AniList.Statuses, eff.Household.Progress)
			}
		})
	}
}

func TestListsSaveNeedsCSRFAndAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	form := url.Values{"statuses": {"PAUSED"}, "progress": {"max"}}
	c, _ := a.login()
	a.want(a.uiPost("/settings/lists", form, cookie(c)), http.StatusForbidden)
	tokens := scopeTokens(t, a)
	for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
		a.want(a.uiPost("/settings/lists", form, tokens[sc]), http.StatusForbidden)
	}
	if got := a.srv.effective(context.Background()).AniList.Statuses; !slices.Equal(got, []string{"CURRENT", "REPEATING", "PLANNING"}) {
		t.Fatalf("a refused request stored %v", got)
	}
	before := len(auditRows(t, a))
	a.want(a.uiPost("/settings/lists", form, uiSession(a)), http.StatusSeeOther)
	rows := auditRows(t, a)
	if len(rows) != before+1 || rows[0].Action != "settings.lists" || rows[0].Via != "ui" {
		t.Errorf("audit rows %+v", rows)
	}
	if got := a.srv.effective(context.Background()).AniList.Statuses; !slices.Equal(got, []string{"PAUSED"}) {
		t.Errorf("stored %v", got)
	}
}

// Every list type can be added from Lists: Kitsu, a second AniList account and a second
// MyAnimeList account, the latter two with a name.
func TestListsAddEveryListType(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	body := a.page("GET", listsPath, nil, 200).Body.String()
	// AniList is in "Add an integration", Kitsu and MyAnimeList (frozen) in the collapsed section.
	main := mainOf(t, body)
	for _, want := range []string{"Kitsu", "AniList (another account)", "MyAnimeList (another account)"} {
		if !strings.Contains(main, want) {
			t.Errorf("Lists offers no %q:\n%s", want, main)
		}
	}
	for _, id := range []string{"add-lists-kitsu", "add-lists-anilist", "add-lists-myanimelist"} {
		form := panelOf(body, id)
		if !strings.Contains(form, `action="`+integrationsPath+`#`+id+`"`) || !strings.Contains(form, `name="name"`) {
			t.Errorf("%s: no add form with a name field:\n%s", id, form)
		}
		if strings.Contains(form, "[lists]") || strings.Contains(form, "[[lists]]") {
			t.Errorf("%s names a TOML table:\n%s", id, form)
		}
		noCommand(t, id, form)
	}
}

func TestListsSecondAniListAccount(t *testing.T) {
	t.Parallel()
	a := integrationEnv(t)
	ctx := t.Context()

	// No name: the anilist instance has the default one.
	before := storedSetting(t, a.env, "lists")
	body := a.page("POST", integrationsPath, url.Values{"kind": {"list"}, "type": {"anilist"}, "client_id": {"12345"}}, 200).Body.String()
	if form := panelOf(body, "add-lists-anilist"); !strings.Contains(form, `aria-invalid="true" aria-describedby="err-name"`) {
		t.Errorf("the name is not marked:\n%s", form)
	}
	if got := storedSetting(t, a.env, "lists"); got != before {
		t.Errorf("lists changed: %s", got)
	}

	loc := a.post(integrationsPath, url.Values{"kind": {"list"}, "type": {"anilist"}, "name": {"work"}, "client_id": {"12345"}})
	if !strings.HasPrefix(loc, listsPath+"?") || !strings.HasSuffix(loc, "#c-lists-work") {
		t.Errorf("Location = %s", loc)
	}
	var names []string
	for _, inst := range adapters.Instances(a.srv.effective(ctx)) {
		if inst.Kind == provider.KindList {
			names = append(names, inst.Name)
		}
	}
	for _, want := range []string{"anilist", "work", "myanimelist"} {
		if !slices.Contains(names, want) {
			t.Errorf("list instances %v lack %s", names, want)
		}
	}
	card := panelOf(a.page("GET", listsPath, nil, 200).Body.String(), "c-lists-work")
	for _, want := range []string{"work (AniList)", "<summary>Edit</summary>", "Test the connection", "<summary>Remove</summary>",
		"/settings/credentials/lists.work.token/oauth/paste", "Connect through the pin flow or the authorization-code flow."} {
		if !strings.Contains(card, want) {
			t.Errorf("the work card lacks %q:\n%s", want, card)
		}
	}

	// An edit keeps the keys the form does not declare.
	lists := a.srv.effective(ctx).Lists
	raw, err := json.Marshal(append(slices.Clone(lists[:1]), map[string]any{"type": "anilist", "name": "work", "client_id": "12345", "statuses": []string{"CURRENT"}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Store(ctx, a.st, a.cfg, map[string]json.RawMessage{"lists": raw}); err != nil {
		t.Fatal(err)
	}
	if loc := a.post(integrationsPath+"/lists.work", url.Values{"client_id": {"777"}}); !strings.HasSuffix(loc, "#c-lists-work") {
		t.Errorf("edit Location = %s", loc)
	}
	if got := storedSetting(t, a.env, "lists"); !sameJSON(t, got,
		`[{"type":"myanimelist"},{"type":"anilist","name":"work","client_id":"777","statuses":["CURRENT"]}]`) {
		t.Errorf("lists after the edit = %s", got)
	}

	// The follow target is named in Remove's sentence.
	if err := a.st.SetSettingJSON(ctx, listsync.FollowTargetSetting, "work"); err != nil {
		t.Fatal(err)
	}
	card = panelOf(a.page("GET", listsPath, nil, 200).Body.String(), "c-lists-work")
	for _, want := range []string{"its series stay in the library and are no longer synced from that account",
		"It is the follow target: follow_series then has no target until another account is chosen."} {
		if !strings.Contains(card, want) {
			t.Errorf("Remove of the follow target lacks %q:\n%s", want, card)
		}
	}
	if mal := panelOf(a.page("GET", listsPath, nil, 200).Body.String(), "c-lists-myanimelist"); strings.Contains(mal, "follow target:") {
		t.Errorf("another account's Remove names the follow target:\n%s", mal)
	}

	loc = a.post(integrationsPath+"/lists.work/remove", url.Values{})
	if !strings.HasPrefix(loc, listsPath) || strings.Contains(loc, "#") {
		t.Errorf("remove Location = %s", loc)
	}
	if got := storedSetting(t, a.env, "lists"); !sameJSON(t, got, `[{"type":"myanimelist"}]`) {
		t.Errorf("lists after the remove = %s", got)
	}
	if !slices.ContainsFunc(a.srv.instances(ctx), func(i provider.Instance) bool { return i.Name == "anilist" }) {
		t.Error("the anilist instance is gone")
	}
}

func TestListsEmptyState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Instances = func(context.Context) []provider.Instance { return nil }
	body := mainOf(t, e.page("GET", listsPath, nil, 200).Body.String())
	for _, want := range []string{"<strong>No list is set up</strong>", "Add AniList, Kitsu or MyAnimeList below."} {
		if !strings.Contains(body, want) {
			t.Errorf("Lists lacks %q:\n%s", want, body)
		}
	}
}
