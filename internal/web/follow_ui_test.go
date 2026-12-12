// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestFollowUI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := followEnv(t, "anilist")
	e.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	// Frieren is not in the library yet.
	if err := e.st.DeleteSeries(ctx, 154587); err != nil {
		t.Fatal(err)
	}

	// The filter alone asks no metadata site: no search results without find.
	if body := e.page("GET", "/series?q=frieren", nil, 200).Body.String(); strings.Contains(body, `action="/follow"`) {
		t.Error("search results without find=1")
	}
	// Search results: a show not in the catalog gets a Follow button with its ID in the
	// follow target's namespace.
	body := e.page("GET", "/series?q=frieren&find=1", nil, 200).Body.String()
	if !strings.Contains(body, `action="/follow"`) || !strings.Contains(body, `name="namespace" value="anilist"`) || !strings.Contains(body, `name="id" value="154587"`) {
		t.Fatalf("no Follow button on catalog results: %s", body)
	}
	rec := e.page("POST", "/follow", url.Values{"namespace": {"anilist"}, "id": {"154587"}}, 303)
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/series/") {
		t.Fatalf("redirect %q", loc)
	}
	id, err := e.st.SeriesOfExternalID(ctx, "anilist", "154587")
	if err != nil {
		t.Fatal(err)
	}
	sr, err := e.st.GetSeries(ctx, id)
	if err != nil || !sr.Monitored {
		t.Fatalf("followed series %+v, %v", sr, err)
	}
	// Followed: no Follow button in the results any more, Unfollow on the series page.
	if body := e.page("GET", "/series?q=frieren&find=1", nil, 200).Body.String(); strings.Contains(body, `name="id" value="154587"`) {
		t.Error("Follow button for a show already in the catalog")
	}
	page := e.page("GET", "/series/"+itoa(id)+"?tab=settings", nil, 200).Body.String()
	if strings.Contains(page, "/follow\"") || !strings.Contains(page, "/unfollow") {
		t.Errorf("followed series page: %s", page)
	}

	// Remove asks for the confirmation.
	un := "/series/" + itoa(id) + "/unfollow"
	if body := e.page("POST", un, url.Values{"how": {"remove"}}, 400).Body.String(); !strings.Contains(body, "confirm it") {
		t.Errorf("remove without confirm: %s", body)
	}
	if sr, _ := e.st.GetSeries(ctx, id); !sr.Monitored {
		t.Error("refused remove changed the series")
	}
	rec = e.page("POST", un, url.Values{"how": {"remove"}, "confirm": {"yes"}}, 303)
	if !strings.Contains(rec.Header().Get("Location"), "msg=") {
		t.Errorf("confirmed remove: %q", rec.Header().Get("Location"))
	}

	// Unmonitored series page: Follow button, which posts and monitors.
	page = e.page("GET", "/series/"+itoa(id)+"?tab=settings", nil, 200).Body.String()
	if !strings.Contains(page, "/series/"+itoa(id)+"/follow") {
		t.Fatalf("no Follow button on an unmonitored series: %s", page)
	}
	e.page("POST", "/series/"+itoa(id)+"/follow", nil, 303)
	if sr, _ := e.st.GetSeries(ctx, id); !sr.Monitored {
		t.Error("follow did not monitor the series")
	}

	// Several accounts and no target: the button is replaced by the reason.
	e2 := followEnv(t, "alice", "bob")
	e2.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	body = e2.page("GET", "/series?q=frieren&find=1", nil, 200).Body.String()
	if strings.Contains(body, `action="/follow"`) || !strings.Contains(body, "none is the follow target") ||
		!strings.Contains(body, `href="/settings"`) {
		t.Errorf("no-target case: %s", body)
	}
	// No writable account.
	e3 := followEnv(t)
	e3.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	if body = e3.page("GET", "/series?q=frieren&find=1", nil, 200).Body.String(); !strings.Contains(body, "No connected list account") {
		t.Errorf("no-account case: %s", body)
	}
}

func TestConnectionsFollowTarget(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "alice", "bob")
	// The card says an account can add shows only when it is connected, so give the fake
	// accounts a token: their badge turns from "needs setup" to "ready".
	connectLists(t, e, "alice", "bob")
	body := e.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(body, "can add shows to your list") ||
		!strings.Contains(body, `action="/settings/connections/follow-target"`) || !strings.Contains(body, `<select name="account">`) {
		t.Fatalf("lists page: %s", body)
	}
	// The form comes back to Lists, also with a refusal.
	rec := e.page("POST", "/settings/connections/follow-target", url.Values{"account": {"bob"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/settings/lists?") {
		t.Errorf("saved: back to %q", loc)
	}
	if got, _ := listsync.FollowTarget(context.Background(), e.st); got != "bob" {
		t.Fatalf("target %q", got)
	}
	rec = e.page("POST", "/settings/connections/follow-target", url.Values{"account": {"nobody"}}, 303)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/settings/lists?") || !strings.Contains(loc, "err=") {
		t.Errorf("refused: back to %q", loc)
	}
	body = e.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(body, "<option selected>bob</option>") || !strings.Contains(body, "follow target") {
		t.Errorf("target not shown: %s", body)
	}
	// One writable account: text but no select.
	e1 := followEnv(t, "solo")
	connectLists(t, e1, "solo")
	body = e1.page("GET", "/settings/lists", nil, 200).Body.String()
	if !strings.Contains(body, "can add shows to your list") || strings.Contains(body, "follow-target") {
		t.Errorf("single account: %s", body)
	}
}

// connectLists stores a token for each named list account so its card reads as connected.
func connectLists(t *testing.T, e *env, names ...string) {
	t.Helper()
	ctx := context.Background()
	for _, n := range names {
		if err := e.vault.Set(ctx, "lists."+n+".token", "tok", "test"); err != nil {
			t.Fatalf("could not store the token of %s: %v", n, err)
		}
	}
}

func TestFollowFormsNeedACSRFToken(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	form := func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }
	a.want(a.do("POST", "/follow", "namespace=anilist&id=154587", cookie(c), form), 403)
	a.want(a.do("POST", "/series/1/follow", "csrf_token=wrong", cookie(c), form), 403)
	a.want(a.do("POST", "/series/1/unfollow", "how=remove&confirm=yes", cookie(c), form), 403)
	a.want(a.do("POST", "/settings/connections/follow-target", "account=bob", cookie(c), form), 403)
}

// A writable account whose credentials are not in place (no token, so its badge is a
// failure) must not claim it can add shows: the card says so only when it is connected.
func TestConnectionsOnlyConnectedAccountsOfferToAdd(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "alice", "bob") // writable, but no token stored: the badge is "needs setup"
	body := e.page("GET", "/settings", nil, 200).Body.String()
	if strings.Contains(body, "can add shows to your list") {
		t.Errorf("a not-connected account offers to add shows:\n%s", body)
	}
}

// A catalog search that finds nothing or fails says so, on the follow page and on the folder
// page; neither renders as an empty list.
func TestCatalogSearchStates(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	fake := metadatatest.NewFake(metadatatest.Sample()...)
	e.srv.o.Syncer.Metadata = []metadata.Provider{fake}
	pages := map[string]string{"follow": "/series?find=1&q=", "folder": "/folders?path=Somewhere&q="}

	for name, base := range pages {
		body := e.page("GET", base+"zzzznothing", nil, 200).Body.String()
		if !strings.Contains(body, "Nothing found on AniList for zzzznothing.") || strings.Contains(body, `role="alert"`) {
			t.Errorf("%s page, zero hits: %s", name, body)
		}
	}
	fake.SetUnavailable(true)
	for name, base := range pages {
		body := e.page("GET", base+"frieren", nil, 200).Body.String()
		if !strings.Contains(body, `class="alert bad" role="alert"`) || !strings.Contains(body, "Search failed") || strings.Contains(body, "Nothing found on AniList") {
			t.Errorf("%s page, search error: %s", name, body)
		}
	}
}

// AniList finding only shows already in the catalog is not "nothing found", on both pages.
func TestCatalogSearchAllInCatalog(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	e.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()[0])}
	x := store.ExternalID{Namespace: "anilist", ID: "154587", SeriesID: 154587, Source: "list", Entry: true}
	if err := e.st.PutExternalID(context.Background(), x); err != nil {
		t.Fatal(err)
	}
	for name, base := range map[string]string{"follow": "/series?find=1&q=", "folder": "/folders?path=Somewhere&q="} {
		body := e.page("GET", base+"frieren", nil, 200).Body.String()
		if strings.Contains(body, "Nothing found") || !strings.Contains(body, "Every match is already in your list.") {
			t.Errorf("%s page, all hits in the catalog: %s", name, body)
		}
	}
}

// An empty or blank search box searches nothing: no failure alert, no "Nothing found".
func TestCatalogSearchEmptyQuery(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	e.srv.o.Syncer.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	for _, u := range []string{"/series?find=1", "/series?find=1&q=+++"} {
		main := mainOf(t, e.page("GET", u, nil, 200).Body.String())
		for _, bad := range []string{"Search failed", `class="alert bad"`, "Nothing found on AniList"} {
			if strings.Contains(main, bad) {
				t.Errorf("%s shows %q: %s", u, bad, main)
			}
		}
	}
}

// failingList is a list account whose writes fail with err.
type failingList struct {
	fakeAccount
	err error
}

func (f failingList) SaveEntry(context.Context, provider.ExternalID, animelist.EntryUpdate) (animelist.Entry, error) {
	return animelist.Entry{}, f.err
}

// failWrites makes every write of the env's one list account fail with err.
func failWrites(e *env, err error) {
	l := &e.srv.o.Syncer.Lists[0]
	l.Provider = failingList{l.Provider.(fakeAccount), err}
}

func TestFollowFormErrors(t *testing.T) {
	t.Parallel()
	const connections = `href="/settings"`
	post := func(e *env, id string, want int) string {
		t.Helper()
		return e.page("POST", "/follow", url.Values{"namespace": {"anilist"}, "id": {id}}, want).Body.String()
	}

	// The list site fails: 502, the follow page with the error and the typed id.
	e := followEnv(t, "anilist")
	failWrites(e, errors.New("connection refused"))
	body := post(e, "154587", 502)
	if !strings.Contains(body, "The list site did not answer") || !strings.Contains(body, `name="id" value="154587"`) {
		t.Errorf("list site down: %s", body)
	}

	// A bad id: 400 with a form error.
	e = followEnv(t, "anilist")
	body = post(e, "abc", 400)
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "not a valid AniList id") || !strings.Contains(body, `value="abc"`) {
		t.Errorf("bad id: %s", body)
	}

	// An expired token: 409, a link to Connections, no command.
	e = followEnv(t, "anilist")
	failWrites(e, provider.Unauthorized("anilist: token rejected; run `mimamori auth anilist`"))
	body = post(e, "154587", 409)
	if !strings.Contains(body, connections) || strings.Contains(body, "mimamori auth") {
		t.Errorf("expired token: %s", body)
	}

	// No list account connected: the same.
	e = newEnv(t)
	body = post(e, "154587", 409)
	if !strings.Contains(body, connections) {
		t.Errorf("not connected: %s", body)
	}
}

func TestUnfollowFormErrors(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	e.page("POST", "/follow", url.Values{"namespace": {"anilist"}, "id": {"154587"}}, 303)
	id, err := e.st.SeriesOfExternalID(context.Background(), "anilist", "154587")
	if err != nil {
		t.Fatal(err)
	}
	failWrites(e, errors.New("timeout"))
	body := e.page("POST", "/series/"+itoa(id)+"/unfollow", url.Values{"how": {"pause"}}, 502).Body.String()
	if !strings.Contains(body, "The list site did not answer") || !strings.Contains(body, `id="actions"`) {
		t.Errorf("unfollow with the list site down: %s", body)
	}
}
