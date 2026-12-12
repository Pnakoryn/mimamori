// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// post sends a form to target, expects a redirect and returns the Location header.
func (e *env) post(target string, form url.Values) string {
	e.t.Helper()
	return e.page("POST", target, form, http.StatusSeeOther).Header().Get("Location")
}

func validSettings() url.Values {
	return url.Values{
		"anilist_sync": {"2h"}, "feed_interval": {"20m"}, "backfill": {"8h"}, "track": {"30s"},
	}
}

func TestSettingsPageSaveAndEffect(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	body := e.page("GET", "/settings", nil, 200).Body.String()
	for _, w := range []string{"dry run", "/settings/downloads#dry-run"} {
		if !strings.Contains(body, w) {
			t.Errorf("settings page lacks %q", w)
		}
	}
	if !strings.Contains(e.page("GET", clientPath, nil, 200).Body.String(), "Test the login") {
		t.Error("the Download client page lacks the client's test")
	}
	if strings.Contains(body, `action="/settings/mode"`) || strings.Contains(body, "no restart is needed") {
		t.Error("the connections page keeps the mode form or claims no restart is needed")
	}
	if body = e.page("GET", "/settings/downloads", nil, 200).Body.String(); !strings.Contains(body, `action="/settings/mode"`) ||
		!strings.Contains(body, `name="mode" value="auto"`) {
		t.Error("What to download lacks the mode controls")
	}
	body = e.page("GET", "/settings", nil, 200).Body.String()
	if strings.Contains(body, `action="/settings/credentials/qbittorrent.password"`) {
		t.Error("the qBittorrent password has a second place to set it")
	}
	if strings.Contains(body, `name="anilist_sync"`) {
		t.Error("the tuning options moved to Settings → Advanced")
	}
	body = e.page("GET", "/settings/system", nil, 200).Body.String()
	for _, w := range []string{`name="anilist_sync" value="1h"`} {
		if !strings.Contains(body, w) {
			t.Errorf("advanced page lacks %q", w)
		}
	}

	// The grace period and the stall timeout are saved on What to download; the intervals
	// form and its reset leave them alone.
	e.post("/settings/downloads/timing", url.Values{"wanted_grace": {"12h"}, "stall_timeout": {"2h"}, "expire": {"7d"}})
	form := validSettings()
	form.Set("track", "1m") // the value in force: not stored
	loc := e.post("/settings", form)
	if !strings.HasPrefix(loc, "/settings/system?") || !strings.Contains(loc, "msg=Settings+saved") {
		t.Errorf("redirect %q", loc)
	}
	// What the runs and the scheduler read: the stored settings.
	eff, err := settings.Effective(ctx, e.st, e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Schedule.AniListSync.Std() != 2*time.Hour || eff.Schedule.Track.Std() != time.Minute || eff.Planner.FeedInterval.Std() != 20*time.Minute ||
		eff.Dispatch.StallTimeout.Std() != 2*time.Hour {
		t.Errorf("effective config %+v", eff)
	}
	if e.cfg.Schedule.AniListSync.Std() != time.Hour {
		t.Error("the loaded config was modified")
	}
	if g, _ := wanted.Grace(ctx, e.st); g != 12*time.Hour {
		t.Errorf("grace %v", g)
	}
	// Only values that changed are stored.
	stored := storedSettings(t, e.st)
	if _, ok := stored["schedule.anilist_sync"]; !ok {
		t.Errorf("stored %v", stored)
	}
	if _, ok := stored["schedule.track"]; ok {
		t.Errorf("unchanged track stored: %v", stored)
	}
	page := e.page("GET", "/settings/system", nil, 200).Body.String()
	if !strings.Contains(page, `name="anilist_sync" value="2h"`) || !strings.Contains(page, "Reset to the defaults") {
		t.Errorf("saved values not shown:\n%s", page)
	}

	// Resetting returns the intervals to the defaults and keeps the grace period and the stall timeout.
	e.post("/settings/reset", url.Values{})
	if stored := storedSettings(t, e.st); len(stored) != 1 || len(stored["dispatch.stall_timeout"]) == 0 {
		t.Errorf("stored after reset %v", stored)
	}
	if g, _ := wanted.Grace(ctx, e.st); g != 12*time.Hour {
		t.Errorf("grace %v", g)
	}
}

func TestSettingsAreValidatedServerSide(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, mutate := range map[string]func(url.Values){
		"anilist_sync":  func(v url.Values) { v.Set("anilist_sync", "soon") },
		"track":         func(v url.Values) { v.Set("track", "0s") },
		"feed_interval": func(v url.Values) { v.Set("feed_interval", "") },
	} {
		v := validSettings()
		mutate(v)
		rec := e.page("POST", "/settings", v, http.StatusOK)
		if body := rec.Body.String(); !strings.Contains(body, "Not saved") || !strings.Contains(body, name) {
			t.Errorf("%s: no explanation in\n%s", name, body)
		}
	}
	// A refused form saves nothing, not even its valid fields.
	if stored := storedSettings(t, e.st); len(stored) != 0 {
		t.Errorf("stored %v", stored)
	}
	// And shows what was typed.
	v := validSettings()
	v.Set("track", "banana")
	if body := e.page("POST", "/settings", v, 200).Body.String(); !strings.Contains(body, `value="banana"`) {
		t.Error("the rejected input is not shown again")
	}
}

func TestQBitTestButton(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var asked atomic.Int32
	e.srv.o.QBitTest = func(context.Context) *doctor.Report {
		asked.Add(1)
		return &doctor.Report{Results: []doctor.Result{
			{Name: "qbittorrent login", Status: doctor.Fail, Detail: "connection refused", Hint: "Nothing answers."},
		}}
	}
	body := e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200).Body.String()
	if asked.Load() != 1 || !strings.Contains(body, `class="alert bad" role="alert"`) || !strings.Contains(body, "connection refused") ||
		!strings.Contains(body, "Nothing answers.") {
		t.Errorf("qbittorrent test page:\n%s", body)
	}
}

func TestSettingsNeedCSRFToken(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	a.open()
	cookie1, csrf := a.login()
	for _, target := range []string{"/settings", "/settings/mode", "/settings/downloads/expire", "/settings/downloads/timing", "/settings/upgrades", "/settings/connections/test/qbittorrent", "/settings/anilist",
		"/settings/anilist/connect", "/rules", "/rules/1/delete", "/groups/add", "/groups/order"} {
		rec := a.do("POST", target, "x=1", header("Content-Type", "application/x-www-form-urlencoded"), cookie(cookie1))
		a.want(rec, http.StatusForbidden)
	}
	// With the token the request gets through to the handler.
	rec := a.do("POST", "/groups/add", "csrf_token="+url.QueryEscape(csrf)+"&name=Foo",
		header("Content-Type", "application/x-www-form-urlencoded"), cookie(cookie1))
	a.want(rec, http.StatusSeeOther)
	// Pages need a login.
	a.want(a.do("GET", "/settings", "", header("Accept", "text/html")), http.StatusSeeOther)
	a.want(a.do("GET", anilist.CallbackPath+"?code=x&state=y", "", header("Accept", "text/html")), http.StatusSeeOther)
}

// --- rules ---

func ruleForm(name, action string, conds ...[3]string) url.Values {
	v := url.Values{"name": {name}, "action": {action}, "match": {"all"}, "enabled": {"1"}}
	for _, c := range conds {
		v.Add("cond_field", c[0])
		v.Add("cond_op", c[1])
		v.Add("cond_value", c[2])
	}
	return v
}

func ruleNames(t *testing.T, e *env) []string {
	t.Helper()
	rs, err := e.st.ListRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.Name)
	}
	return out
}

func TestRulesEditor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if body := e.page("GET", "/rules", nil, 200).Body.String(); !strings.Contains(body, "There are no rules") {
		t.Errorf("empty list:\n%s", body)
	}
	if body := e.page("GET", "/rules/new", nil, 200).Body.String(); !strings.Contains(body, `name="cond_field"`) ||
		!strings.Contains(body, "release_group") && !strings.Contains(body, "group") {
		t.Errorf("new rule form:\n%s", body)
	}

	e.post("/rules", ruleForm("No CAM", "discard", [3]string{"release.title", "contains", "cam"}, [3]string{"", "eq", ""}))
	e.post("/rules", ruleForm("Prefer 1080p", "prefer", [3]string{"episode.resolution", "eq", "1080"}))
	e.post("/rules", ruleForm("Third", "discard", [3]string{"release.title", "contains", "x"}))
	// New rules go to the top.
	if got := ruleNames(t, e); !slices.Equal(got, []string{"Third", "Prefer 1080p", "No CAM"}) {
		t.Fatalf("order %v", got)
	}
	rs, _ := e.st.ListRules(ctx)
	if len(rs[2].Conditions) != 1 {
		t.Errorf("the empty condition row was kept: %+v", rs[2].Conditions)
	}

	// Reorder: move the last one up, then the first one down.
	e.post(fmt.Sprintf("/rules/%d/move", rs[2].ID), url.Values{"dir": {"up"}})
	if got := ruleNames(t, e); !slices.Equal(got, []string{"Third", "No CAM", "Prefer 1080p"}) {
		t.Errorf("after move up %v", got)
	}
	e.post(fmt.Sprintf("/rules/%d/move", rs[0].ID), url.Values{"dir": {"down"}})
	if got := ruleNames(t, e); !slices.Equal(got, []string{"No CAM", "Third", "Prefer 1080p"}) {
		t.Errorf("after move down %v", got)
	}
	// Moving past the end changes nothing.
	first, _ := e.st.ListRules(ctx)
	e.post(fmt.Sprintf("/rules/%d/move", first[0].ID), url.Values{"dir": {"up"}})
	if got := ruleNames(t, e); !slices.Equal(got, []string{"No CAM", "Third", "Prefer 1080p"}) {
		t.Errorf("after move past the top %v", got)
	}

	// Disable and edit.
	id := first[0].ID
	e.post(fmt.Sprintf("/rules/%d/enable", id), url.Values{"enabled": {"0"}})
	if r, _ := e.st.GetRule(ctx, id); r.Enabled {
		t.Error("rule still enabled")
	}
	if body := e.page("GET", fmt.Sprintf("/rules/%d", id), nil, 200).Body.String(); !strings.Contains(body, `value="No CAM"`) ||
		!strings.Contains(body, `value="cam"`) {
		t.Errorf("edit form:\n%s", body)
	}
	form := ruleForm("No cam or ts", "discard", [3]string{"release.title", "contains", "ts"})
	form["scope"] = []string{"130003", "154587"} // a <select multiple> posts one value per series
	form.Del("enabled")
	e.post(fmt.Sprintf("/rules/%d", id), form)
	r, _ := e.st.GetRule(ctx, id)
	if r.Name != "No cam or ts" || r.Enabled || !slices.Equal(r.Scope, []int64{130003, 154587}) || r.Conditions[0].Value != "ts" {
		t.Errorf("rule after edit %+v", r)
	}
	if got := ruleNames(t, e); got[0] != "No cam or ts" {
		t.Errorf("an edit moved the rule: %v", got)
	}
	body := e.page("GET", fmt.Sprintf("/rules/%d", id), nil, 200).Body.String()
	for _, w := range []string{`<select name="scope" multiple`, `<option value="130003" selected>Bocchi the Rock!</option>`,
		`<option value="154587" selected>`} {
		if !strings.Contains(body, w) {
			t.Errorf("rule form lacks %q", w)
		}
	}
	_, row, _ := strings.Cut(body, `name="cond_op"`) // the first condition row: release.title
	row, _, _ = strings.Cut(row, "</select>")
	if !strings.Contains(row, `<option value="contains" selected>contains</option>`) || strings.Contains(row, `value="gt"`) {
		t.Errorf("the Test list of a release.title row is not narrowed:\n%s", body)
	}
	if body := e.page("GET", "/rules", nil, 200).Body.String(); !strings.Contains(body, "Bocchi the Rock!") ||
		!strings.Contains(body, "disabled") {
		t.Errorf("rules list:\n%s", body)
	}

	e.post(fmt.Sprintf("/rules/%d/delete", id), url.Values{})
	if got := ruleNames(t, e); len(got) != 2 {
		t.Errorf("after delete %v", got)
	}
	e.page("GET", "/rules/9999", nil, 404)
	e.page("POST", "/rules/9999/move", url.Values{"dir": {"up"}}, 404)
}

func TestRulesAreValidatedServerSide(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, form := range map[string]url.Values{
		"no name":       ruleForm(" ", "discard"),
		"bad action":    ruleForm("x", "destroy"),
		"unknown field": ruleForm("x", "discard", [3]string{"nonsense", "eq", "1"}),
		"op for field":  ruleForm("x", "discard", [3]string{"release.title", "gt", "1"}),
		"bad regex":     ruleForm("x", "discard", [3]string{"release.title", "regex", "("}),
		"bad number":    ruleForm("x", "discard", [3]string{"release.seeders", "gt", "many"}),
		"bad scope": func() url.Values {
			v := ruleForm("x", "discard")
			v.Set("scope", "frieren")
			return v
		}(),
	} {
		rec := e.page("POST", "/rules", form, http.StatusOK)
		if body := rec.Body.String(); !strings.Contains(body, "Not saved") {
			t.Errorf("%s: no explanation in\n%s", name, body)
		}
	}
	if got := ruleNames(t, e); len(got) != 0 {
		t.Errorf("invalid rules were saved: %v", got)
	}
	// What was typed comes back.
	rec := e.page("POST", "/rules", ruleForm("Keep me", "discard", [3]string{"release.title", "regex", "("}), 200)
	if body := rec.Body.String(); !strings.Contains(body, `value="Keep me"`) || !strings.Contains(body, `value="("`) {
		t.Errorf("input not shown again:\n%s", body)
	}
	// A rule that is valid stays valid through an update, an invalid update changes nothing.
	e.post("/rules", ruleForm("ok", "discard", [3]string{"release.title", "contains", "x"}))
	rs, _ := e.st.ListRules(context.Background())
	e.page("POST", fmt.Sprintf("/rules/%d", rs[0].ID), ruleForm("ok", "discard", [3]string{"release.title", "regex", "("}), 200)
	if r, _ := e.st.GetRule(context.Background(), rs[0].ID); r.Conditions[0].Op != "contains" {
		t.Errorf("an invalid update changed the rule: %+v", r)
	}
}

// --- groups ---

func globalGroups(t *testing.T, e *env, series int64) []string {
	t.Helper()
	gs, err := e.st.ListGroupPriority(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range gs {
		if g.SeriesID == series {
			out = append(out, g.Group)
		}
	}
	return out
}

func TestGroupPriorityEditor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.post("/groups/add", url.Values{"name": {"SubsPlease, Erai-raws\nASW"}})
	e.post("/groups/add", url.Values{"name": {"subsplease"}}) // a duplicate, ignoring case
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"SubsPlease", "Erai-raws", "ASW"}) {
		t.Fatalf("groups %v", got)
	}
	e.post("/groups/move", url.Values{"series": {"0"}, "name": {"ASW"}, "dir": {"up"}})
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"SubsPlease", "ASW", "Erai-raws"}) {
		t.Errorf("after move %v", got)
	}
	e.post("/groups/move", url.Values{"name": {"SubsPlease"}, "dir": {"up"}}) // at the top already
	// The drag-and-drop shortcut posts the whole order.
	e.post("/groups/order", url.Values{"series": {"0"}, "group": {"Erai-raws", "SubsPlease", "ASW"}})
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "SubsPlease", "ASW"}) {
		t.Errorf("after order %v", got)
	}
	// A stale order (a group missing or added) is refused and changes nothing.
	loc := e.post("/groups/order", url.Values{"group": {"SubsPlease", "Erai-raws"}})
	if !strings.Contains(loc, "err=") {
		t.Errorf("stale order accepted: %q", loc)
	}
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "SubsPlease", "ASW"}) {
		t.Errorf("a stale order changed the list: %v", got)
	}
	loc = e.post("/groups/remove", url.Values{"name": {"SubsPlease"}})
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "ASW"}) {
		t.Errorf("after remove %v", got)
	}
	// The message names the group and offers to add it back, at the end of the list.
	loc, frag, _ := strings.Cut(loc, "#") // a browser keeps the fragment to itself
	if frag != "removed" {
		t.Errorf("remove redirects to %q, want the #removed panel", loc)
	}
	body := mainOf(t, e.page("GET", loc, nil, 200).Body.String())
	if !strings.Contains(body, "Erai-raws") || strings.Contains(body, "SubsPlease</span>") ||
		!strings.Contains(body, "Removed SubsPlease. Adding it back puts it at the end of the list.") {
		t.Errorf("groups page after remove (%s):\n%s", loc, body)
	}
	_, undo, _ := strings.Cut(body, `<div id="removed">`)
	if undo, _, _ = strings.Cut(undo, "</div>"); !strings.Contains(undo, `action="/groups/add"`) ||
		!strings.Contains(undo, `name="name" value="SubsPlease"`) || !strings.Contains(undo, ">Add it back</button>") {
		t.Errorf("no Add it back form:\n%s", body)
	}
	e.post("/groups/add", url.Values{"series": {"0"}, "name": {"SubsPlease"}})
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "ASW", "SubsPlease"}) {
		t.Errorf("after adding it back %v", got)
	}
	if body := mainOf(t, e.page("GET", loc, nil, 200).Body.String()); strings.Contains(body, "Add it back") {
		t.Errorf("Add it back offered for a group on the list:\n%s", body)
	}
	e.post("/groups/remove", url.Values{"name": {"SubsPlease"}})

	// A series has its own list, separate from the global one.
	e.post("/groups/add", url.Values{"series": {"130003"}, "name": {"Judas"}})
	e.post("/groups/add", url.Values{"series": {"130003"}, "name": {"ASW"}})
	if got := globalGroups(t, e, 130003); !slices.Equal(got, []string{"Judas", "ASW"}) {
		t.Errorf("series groups %v", got)
	}
	if got := globalGroups(t, e, 0); !slices.Equal(got, []string{"Erai-raws", "ASW"}) {
		t.Errorf("the global list changed: %v", got)
	}
	body = e.page("GET", "/groups?series=130003", nil, 200).Body.String()
	if !strings.Contains(body, "Bocchi the Rock!") || !strings.Contains(body, "Judas") ||
		!strings.Contains(body, "Series with a list of their own") {
		t.Errorf("series groups page:\n%s", body)
	}
	e.post("/groups/clear", url.Values{"series": {"130003"}})
	if got := globalGroups(t, e, 130003); len(got) != 0 {
		t.Errorf("series list not cleared: %v", got)
	}
	e.page("GET", "/groups?series=1", nil, 404)
	e.page("GET", "/groups?series=x", nil, 400)
	e.page("POST", "/groups/clear", url.Values{}, 400) // not for the global list
	e.page("POST", "/groups/add", url.Values{"name": {" , "}}, 303)
}

// --- AniList ---

// fakeAniList serves the GraphQL endpoint (Viewer) and the OAuth token endpoint.
type fakeAniList struct {
	users     map[string]string // token → user name
	codes     map[string]string // code → token
	exchanged atomic.Int32
	srv       *httptest.Server
}

func newFakeAniList(t *testing.T) *fakeAniList {
	t.Helper()
	f := &fakeAniList{users: map[string]string{}, codes: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		name, ok := f.users[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"errors":[{"message":"Invalid token","status":400}],"data":{"Viewer":null}}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"Viewer":{"id":42,"name":%q}}}`, name)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.exchanged.Add(1)
		tok, ok := f.codes[in["code"]]
		if !ok || in["client_secret"] != "s3cret" || in["client_id"] != "123" ||
			in["redirect_uri"] != "https://anime.lan/auth/anilist/callback" || in["grant_type"] != "authorization_code" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":"invalid_request","message":"bad code"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"token_type":"Bearer","expires_in":3600,"access_token":%q}`, tok)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func jwtWithExp(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".sig"
}

func anilistEnv(t *testing.T) (*env, *fakeAniList) {
	e := newEnv(t)
	f := newFakeAniList(t)
	e.srv.o.AniListURL = f.srv.URL + "/graphql"
	e.srv.o.AniListTokenURL = f.srv.URL + "/token"
	return e, f
}

func TestAniListPinFlow(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	ctx := context.Background()
	e.cfg.AniList.ClientID = "123"
	body := e.page("GET", "/settings/lists", nil, 200).Body.String()
	for _, w := range []string{`<span class="badge warn">not set up</span>`, "client_id=123", "response_type=token", `name="anilist_token"`, anilist.PinRedirect} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, "Connect with AniList</button>") || strings.Contains(body, "auth/anilist/callback") {
		t.Error("the callback flow is shown while the pin flow is chosen")
	}

	// A token AniList rejects is not stored.
	body = e.page("POST", "/settings/anilist", url.Values{"anilist_token": {"nope"}}, 200).Body.String()
	wantFieldError(t, body, "anilist_token")
	if !strings.Contains(body, "Invalid token") {
		t.Errorf("AniList's reason is not shown:\n%s", body)
	}
	if _, err := anilist.LoadToken(ctx, e.vault); err == nil {
		t.Fatal("a rejected token was stored")
	}

	tok := jwtWithExp(testNow.Add(90 * 24 * time.Hour))
	f.users[tok] = "maxanime"
	loc := e.post("/settings/anilist", url.Values{"anilist_token": {"  " + tok + "\n"}})
	// The card's forms come back to it on Lists.
	if !strings.Contains(loc, "Connected+as+maxanime") || !strings.HasPrefix(loc, "/settings/lists?") || !strings.HasSuffix(loc, "#c-anilist") {
		t.Errorf("redirect %q", loc)
	}
	st, err := anilist.LoadToken(ctx, e.vault)
	if err != nil || st.AccessToken != tok || st.UserName != "maxanime" || st.UserID != 42 ||
		st.ExpiresAt == nil || !st.ExpiresAt.Equal(testNow.Add(90*24*time.Hour).Truncate(time.Second)) {
		t.Fatalf("stored token %+v, %v", st, err)
	}
	// The pipeline's token source uses it at once.
	if got, err := anilist.TokenSource("", e.vault)(ctx); err != nil || got != tok {
		t.Errorf("token source %q, %v", got, err)
	}

	body = e.page("GET", "/settings/lists", nil, 200).Body.String()
	// Saving checked the token with AniList: the badge says it works.
	for _, w := range []string{`<span class="badge ok">working</span>`, "maxanime", "id 42", "2027", "Disconnect"} {
		if w == "2027" {
			w = fmt.Sprint(testNow.Add(90 * 24 * time.Hour).Year())
		}
		if !strings.Contains(body, w) {
			t.Errorf("connected page lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, tok) {
		t.Error("the page shows the token")
	}

	if b := e.page("POST", "/settings/connections/test/anilist", url.Values{}, 200).Body.String(); !strings.Contains(b, "The test passed") {
		t.Errorf("test of the token:\n%s", b)
	}
	delete(f.users, tok) // revoked at AniList
	if b := e.page("POST", "/settings/connections/test/anilist", url.Values{}, 200).Body.String(); !strings.Contains(b, `class="alert bad" role="alert"`) {
		t.Errorf("test of a revoked token:\n%s", b)
	}
	// The rejected token's card says so, not "connected".
	if b := mainOf(t, e.page("GET", "/settings/lists", nil, 200).Body.String()); !strings.Contains(b, `AniList <span class="badge bad">failing</span>`) {
		t.Errorf("card of a rejected token:\n%s", b)
	}

	if loc := e.post("/settings/anilist/disconnect", url.Values{}); !strings.HasPrefix(loc, "/settings/lists?") {
		t.Errorf("disconnect comes back to %q", loc)
	}
	if loc := e.post("/settings/anilist/disconnect", url.Values{"return": {"/setup?step=2"}}); !strings.HasPrefix(loc, "/setup?") {
		t.Errorf("disconnect in the wizard comes back to %q", loc)
	}
	if _, err := anilist.LoadToken(ctx, e.vault); err == nil {
		t.Error("token still stored")
	}
}

func TestAniListExpiredAndConfigToken(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	ctx := context.Background()
	if err := anilist.SaveStoredToken(ctx, e.vault, anilist.StoredToken{AccessToken: "old", SavedAt: testNow.Add(-400 * 24 * time.Hour),
		ExpiresAt: ptr(testNow.Add(-24 * time.Hour)), UserName: "me", UserID: 1}, "test"); err != nil {
		t.Fatal(err)
	}
	if body := e.page("GET", "/settings/lists", nil, 200).Body.String(); !strings.Contains(body, "expired") ||
		!strings.Contains(body, "connect again") {
		t.Errorf("expired token page:\n%s", body)
	}
	// A token from the config file wins and is not replaced or removed from here.
	e.cfg.AniList.Token = config.Secret(jwtWithExp(testNow.Add(24 * time.Hour)))
	body := e.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(body, "the config file") || strings.Contains(body, "Disconnect") || strings.Contains(body, string(e.cfg.AniList.Token)) {
		t.Errorf("config token page:\n%s", body)
	}
}

func TestAniListAuthorizationCodeFlow(t *testing.T) {
	t.Parallel()
	e, f := anilistEnv(t)
	ctx := context.Background()
	e.cfg.BaseURL = "https://anime.lan/"
	e.cfg.AniList.ClientID = "123"
	e.cfg.AniList.ClientSecret = "s3cret"
	f.codes["goodcode"] = "tok-from-code"
	f.users["tok-from-code"] = "codeuser"

	if body := e.page("GET", "/settings/lists", nil, 200).Body.String(); !strings.Contains(body, "https://anime.lan/auth/anilist/callback") ||
		!strings.Contains(body, "Connect with AniList</button>") {
		t.Errorf("page:\n%s", body)
	}
	// Connect redirects to AniList with a state.
	rec := e.page("POST", "/settings/anilist/connect", url.Values{}, http.StatusSeeOther)
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || u.Host != "anilist.co" || u.Path != "/api/v2/oauth/authorize" {
		t.Fatalf("redirect %q", rec.Header().Get("Location"))
	}
	q := u.Query()
	state := q.Get("state")
	if q.Get("response_type") != "code" || q.Get("client_id") != "123" ||
		q.Get("redirect_uri") != "https://anime.lan/auth/anilist/callback" || len(state) < 16 {
		t.Fatalf("authorize query %v", q)
	}

	cb := func(query string) string {
		return e.page("GET", anilist.CallbackPath+"?"+query, nil, http.StatusSeeOther).Header().Get("Location")
	}
	// A wrong state is refused without talking to AniList, and burns the pending state.
	if loc := cb("code=goodcode&state=forged"); !strings.Contains(loc, "err=") || f.exchanged.Load() != 0 {
		t.Errorf("forged state: %q (exchanges %d)", loc, f.exchanged.Load())
	}
	if loc := cb("code=goodcode&state=" + state); !strings.Contains(loc, "err=") || f.exchanged.Load() != 0 {
		t.Errorf("replayed state accepted: %q", loc)
	}

	// The real thing.
	rec = e.page("POST", "/settings/anilist/connect", url.Values{}, http.StatusSeeOther)
	u, _ = url.Parse(rec.Header().Get("Location"))
	state = u.Query().Get("state")
	if loc := cb("code=goodcode&state=" + state); !strings.Contains(loc, "msg=Connected+as+codeuser") {
		t.Fatalf("callback %q", loc)
	}
	st, err := anilist.LoadToken(ctx, e.vault)
	if err != nil || st.AccessToken != "tok-from-code" || st.UserName != "codeuser" || st.ExpiresAt == nil ||
		!st.ExpiresAt.After(time.Now()) {
		t.Fatalf("stored %+v, %v", st, err)
	}
	// The state is single use.
	if loc := cb("code=goodcode&state=" + state); !strings.Contains(loc, "err=") {
		t.Errorf("state reused: %q", loc)
	}

	// A bad code and a refusal show AniList's reason and store nothing new.
	_ = anilist.DeleteToken(ctx, e.vault, "test")
	for _, c := range []struct{ query, want string }{{"code=badcode&state=%s", "bad+code"}, {"error=access_denied&error_description=The+user+denied&state=%s", "denied"},
		{"state=%s", "no+authorization+code"}} {
		rec = e.page("POST", "/settings/anilist/connect", url.Values{}, http.StatusSeeOther)
		u, _ = url.Parse(rec.Header().Get("Location"))
		if loc := cb(fmt.Sprintf(c.query, u.Query().Get("state"))); !strings.Contains(loc, "err=") || !strings.Contains(strings.ToLower(loc), c.want) {
			t.Errorf("callback %q: %q", c.query, loc)
		}
	}
	if _, err := anilist.LoadToken(ctx, e.vault); err == nil {
		t.Error("a failed exchange stored a token")
	}

	// An expired state is refused too.
	rec = e.page("POST", "/settings/anilist/connect", url.Values{}, http.StatusSeeOther)
	u, _ = url.Parse(rec.Header().Get("Location"))
	e.srv.now = func() time.Time { return testNow.Add(time.Hour) }
	if loc := cb("code=goodcode&state=" + u.Query().Get("state")); !strings.Contains(loc, "err=") {
		t.Errorf("expired state: %q", loc)
	}
}

func TestAniListCodeFlowNeedsConfiguration(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	loc := e.post("/settings/anilist/connect", url.Values{})
	if !strings.Contains(loc, "err=") || strings.Contains(loc, "anilist.co") {
		t.Errorf("redirect %q", loc)
	}
}

func TestAdvancedUpgradesForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/quality", nil, 200).Body.String()
	if !strings.Contains(body, `id="upgrades"`) || !strings.Contains(body, `action="/settings/upgrades"`) || strings.Contains(body, "settings set") {
		t.Error("Quality has no upgrades form, or points at `settings set`")
	}
	if strings.Contains(mainOf(t, e.page("GET", "/settings/system", nil, 200).Body.String()), `id="upgrades"`) {
		t.Error("System still has the upgrades panel")
	}
	loc := e.post("/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"720p"}, "cutoff_group_rank": {"2"}})
	if !strings.Contains(loc, "saved") || !strings.HasPrefix(loc, "/settings/quality?") || !strings.HasSuffix(loc, "#upgrades") {
		t.Errorf("redirect %q", loc)
	}
	eff, err := settings.Effective(context.Background(), e.st, e.srv.o.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !eff.Upgrades.Enabled || eff.Upgrades.SkipWatched || eff.Upgrades.CutoffResolution != "720p" || eff.Upgrades.CutoffGroupRank != 2 {
		t.Errorf("upgrades %+v", eff.Upgrades)
	}
	rec := e.page("POST", "/settings/upgrades", url.Values{"enabled": {"1"}, "cutoff_resolution": {"banana"}, "cutoff_group_rank": {"1"}}, http.StatusOK)
	b := rec.Body.String()
	if !strings.Contains(b, "Not saved") || !strings.Contains(b, `value="banana"`) || !strings.Contains(b, "<h1>Quality</h1>") {
		t.Errorf("no error on the card of Quality:\n%s", b)
	}
	wantFieldError(t, b, "cutoff_resolution")
}

// The organise form is on Library, with the Jellyfin layout box.
func TestLibraryOrganiseForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", libraryPath, nil, 200).Body.String()
	if !strings.Contains(body, `action="/settings/organise"`) || !strings.Contains(body, `name="layout"`) {
		t.Error("no organise form with the layout box")
	}
	tmpl := "{title} - S{season:02}E{episode:02}.{ext}"
	loc := e.post("/settings/organise", url.Values{"mode": {"copy"}, "template": {tmpl}, "layout": {"1"}})
	if !strings.Contains(loc, "saved") || !strings.HasPrefix(loc, libraryPath+"?") || !strings.HasSuffix(loc, "#organise") {
		t.Errorf("redirect %q", loc)
	}
	eff, err := settings.Effective(context.Background(), e.st, e.srv.o.Config)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Organise.Mode != "copy" || eff.Organise.Template != tmpl || eff.Organise.Layout != "jellyfin" {
		t.Errorf("organise %+v", eff.Organise)
	}
	if !strings.Contains(e.page("GET", libraryPath, nil, 200).Body.String(), `name="layout" value="1" checked`) {
		t.Error("the stored layout is not checked")
	}
	e.post("/settings/organise", url.Values{"mode": {"copy"}, "template": {tmpl}})
	if eff, err = settings.Effective(context.Background(), e.st, e.srv.o.Config); err != nil || eff.Organise.Layout != "" {
		t.Errorf("layout %q (%v) after an unchecked save", eff.Organise.Layout, err)
	}
	rec := e.page("POST", "/settings/organise", url.Values{"mode": {"sideways"}, "template": {tmpl}}, http.StatusOK)
	if b := rec.Body.String(); !strings.Contains(b, "Not saved") || !strings.Contains(b, "<h1>Library</h1>") {
		t.Errorf("no error on the card:\n%s", b)
	} else {
		wantFieldError(t, b, "mode")
	}
}

func TestLibraryOrganiseModeCase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := settings.SetMany(context.Background(), e.st, e.srv.o.Config, map[string]string{"organise.mode": " Hardlink "}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", libraryPath, nil, 200).Body.String()
	if !strings.Contains(body, `<option value="hardlink" selected>`) {
		t.Errorf("stored mode not selected:\n%s", body)
	}
}

func TestAdvancedBackupForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/system", nil, 200).Body.String()
	if !strings.Contains(body, `action="/settings/backup"`) {
		t.Error("no backup form")
	}
	loc := e.post("/settings/backup", url.Values{"enabled": {"1"}, "interval": {"12h"}, "keep": {"3"}, "dir": {"/srv/bk"}})
	if !strings.Contains(loc, "saved") || !strings.Contains(loc, "restart") {
		t.Errorf("redirect %q", loc)
	}
	eff, err := settings.Effective(context.Background(), e.st, e.srv.o.Config)
	if err != nil {
		t.Fatal(err)
	}
	if b := eff.Backup; !b.Enabled || b.Keep != 3 || b.Dir != "/srv/bk" || time.Duration(b.Interval) != 12*time.Hour {
		t.Errorf("backup %+v", b)
	}
	rec := e.page("POST", "/settings/backup", url.Values{"interval": {"soon"}, "keep": {"3"}}, http.StatusOK)
	if b := rec.Body.String(); !strings.Contains(b, "Not saved") || !strings.Contains(b, `value="soon"`) {
		t.Errorf("no error on the card:\n%s", b)
	} else {
		wantFieldError(t, b, "interval")
	}
}

func TestNotifyEventsForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", notificationsPath, nil, 200).Body.String()
	if !strings.Contains(body, `action="/settings/connections/notify-events#c-notify"`) || strings.Contains(body, "settings set)") {
		t.Error("no notify events form, or the CLI hint is still there")
	}
	// Notifications is its own page, the current tab; Overview does not have the panel.
	for _, want := range []string{"<h1>Notifications</h1>", `<a href="/settings/notifications" aria-current="page">Notifications</a>`, `name="on_added"`, `name="on_disk_space"`} {
		if !strings.Contains(body, want) {
			t.Errorf("Notifications lacks %q", want)
		}
	}
	if overview := mainOf(t, e.page("GET", "/settings", nil, 200).Body.String()); strings.Contains(overview, "#notifications") || strings.Contains(overview, `id="notifications"`) {
		t.Error("Overview still has the Notifications panel")
	}
	// The card's test without htmx answers with this page.
	if b := e.page("POST", "/settings/connections/test/notify", nil, 200).Body.String(); !strings.Contains(b, "<h1>Notifications</h1>") {
		t.Errorf("the notification test answers another page:\n%.300s", mainOf(t, b))
	}
	loc := e.post("/settings/connections/notify-events", url.Values{"on_completed": {"1"}, "on_failed": {"1"}})
	if !strings.Contains(loc, "saved") || !strings.HasPrefix(loc, notificationsPath+"?") || !strings.HasSuffix(loc, "#c-notify") {
		t.Errorf("redirect %q", loc)
	}
	eff, err := settings.Effective(context.Background(), e.st, e.srv.o.Config)
	if err != nil {
		t.Fatal(err)
	}
	if n := eff.Notify; !n.OnCompleted || !n.OnFailed || n.OnAdded || n.OnStalled {
		t.Errorf("notify %+v", n)
	}
}

func TestSettingsLiveInOnePlace(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	editable := regexp.MustCompile(`<input(?: [^>]*)? name="(?:run_caps\.)?per_day"`)
	n := 0
	for _, p := range []string{"/settings", "/settings/downloads", "/settings/gates", "/settings/quality", "/settings/system", "/groups"} {
		for _, m := range editable.FindAllString(e.page("GET", p, nil, 200).Body.String(), -1) {
			if !strings.Contains(m, `type="hidden"`) {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("the daily limit is editable in %d places, want 1 (What to download)", n)
	}
	// The grace period, the stall timeout and how long a pick waits live on What to download,
	// the quality upgrades on Quality.
	for name, home := range map[string]string{`name="wanted_grace"`: "/settings/downloads", `name="stall_timeout"`: "/settings/downloads",
		`name="expire"`: "/settings/downloads", `action="/settings/upgrades"`: "/settings/quality"} {
		var in []string
		for _, p := range []string{"/settings", "/settings/downloads", "/settings/gates", "/settings/quality", "/settings/system", "/groups"} {
			if strings.Contains(mainOf(t, e.page("GET", p, nil, 200).Body.String()), name) {
				in = append(in, p)
			}
		}
		if !slices.Equal(in, []string{home}) {
			t.Errorf("%s is on %v, want only %s", name, in, home)
		}
	}
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	if !strings.Contains(body, "/settings/downloads#per-day") {
		t.Error("gates page does not link to the daily limit")
	}
}

func TestFolderMappingSharedPartial(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fix := e.page("GET", "/series/130003/fix", nil, 200).Body.String()
	tab := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	for _, w := range []string{"Use this folder", "or a folder under the library root"} {
		if !strings.Contains(fix, w) || !strings.Contains(tab, w) {
			t.Errorf("fix page and Settings tab differ on %q", w)
		}
	}
	for _, old := range []string{"Lock folder", "Unmap<", "Forget the folder"} {
		if strings.Contains(fix, old) || strings.Contains(tab, old) {
			t.Errorf("old wording %q is back", old)
		}
	}
}

func TestGatesPageShowsTitles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	if !strings.Contains(body, `<h2>List status</h2>`) || strings.Contains(body, "<code>list_status</code>") {
		t.Errorf("gate chain does not show titles:\n%s", body)
	}
}

func TestActivityFilterIsASelect(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/diagnostics/activity", nil, 200).Body.String()
	if !strings.Contains(body, `<select name="via">`) || strings.Contains(body, "Clear filter") {
		t.Errorf("unfiltered activity page:\n%s", body)
	}
	body = e.page("GET", "/diagnostics/activity?via=api", nil, 200).Body.String()
	if !strings.Contains(body, `<option selected>api</option>`) || !strings.Contains(body, `href="/diagnostics/activity">Clear filter`) {
		t.Errorf("filtered activity page:\n%s", body)
	}
}

func TestSeriesPagesKeepEngineNamesInEngineDetails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	over := e.page("GET", "/series/130003", nil, 200).Body.String()
	for _, w := range []string{`href="/series/130003/search"`, `href="/series/130003/fix"`} {
		if !strings.Contains(over, w) {
			t.Errorf("overview lacks %q", w)
		}
	}
	set := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	if strings.Contains(set, "list_status") || strings.Contains(set, "infohash") {
		t.Error("the settings tab shows engine names outside Engine details")
	}
}
