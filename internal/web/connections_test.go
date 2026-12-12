// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// connectionsEnv is the adapter test environment (a fake indexer that declares credentials)
// with one instance of each other kind configured: a MyAnimeList list, a Transmission client
// and a Jellyfin media server.
func connectionsEnv(t *testing.T) *adapterEnv {
	a := newAdapterEnv(t)
	a.cfg.Lists = []map[string]any{{"type": "myanimelist"}}
	a.cfg.Client = map[string]any{"type": "transmission", "url": "http://10.0.0.7:9091/transmission/rpc"}
	a.cfg.MediaServers = []map[string]any{{"type": "jellyfin", "url": "http://10.0.0.8:8096"}}
	return a
}

// hxPost posts a form the way htmx does.
func hxPost(e *env, target string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), "POST", target, strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("POST %s = %d: %s", target, rec.Code, rec.Body.String())
	}
	return rec
}

func TestConnectionsCardsFollowTheDeclarations(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	body := a.page("GET", "/settings", nil, 200).Body.String()
	// This service and the setup are on System.
	sys := mainOf(t, a.page("GET", systemPath, nil, 200).Body.String())
	for _, want := range []string{"This service", "Run the setup again"} {
		if !strings.Contains(sys, want) {
			t.Errorf("System lacks %q", want)
		}
		if strings.Contains(mainOf(t, body), want) {
			t.Errorf("Overview still has %q", want)
		}
	}
	// The notification card is on Notifications.
	if strings.Contains(mainOf(t, body), `id="c-notify"`) {
		t.Error("Overview still has the notification card")
	}
	if notify := a.page("GET", notificationsPath, nil, 200).Body.String(); !strings.Contains(notify, `id="c-notify"`) {
		t.Error("Notifications lacks the notification card")
	}
	// Overview is the first tab; it holds no card, only a row per service.
	if !strings.Contains(body, `<a href="/settings" aria-current="page">Overview</a>`) {
		t.Error("the page is not the current Overview tab")
	}
	// The media server cards are on Library.
	library := a.page("GET", "/settings/library", nil, 200).Body.String()
	for _, want := range []string{`id="c-media-servers-jellyfin"`, "Media server", "not set up"} {
		if !strings.Contains(library, want) {
			t.Errorf("Library lacks %q", want)
		}
	}
	if strings.Contains(mainOf(t, body), `id="c-media-servers-jellyfin"`) {
		t.Error("the Jellyfin card is still on Overview")
	}
	if strings.Contains(mainOf(t, body), `id="c-client-transmission"`) {
		t.Error("the Transmission card is still on Overview")
	}
	// The clients are on Download client, the frozen Transmission in its collapsed section.
	client := a.page("GET", clientPath, nil, 200).Body.String()
	_, more, _ := strings.Cut(client, `id="more-integrations"`)
	for _, want := range []string{`id="c-client-transmission"`, "http://10.0.0.7:9091/transmission/rpc", "/settings/credentials/client.transmission.password",
		// its settings are the generic form on the card
		`action="/settings/connections/integrations/client.transmission#c-client-transmission"`, "Address of the RPC endpoint"} {
		if !strings.Contains(more, want) {
			t.Errorf("Download client's More integrations lacks %q", want)
		}
	}
	// The list cards are on Lists, the frozen MyAnimeList in its collapsed section.
	lists := a.page("GET", "/settings/lists", nil, 200).Body.String()
	for _, want := range []string{`id="c-anilist"`, `id="c-lists-myanimelist"`, "Anime lists", "More integrations"} {
		if !strings.Contains(lists, want) {
			t.Errorf("Lists lacks %q", want)
		}
	}
	// The source cards are on Release sources: the declared adapter's card and generated
	// form; nyaa's card is its panel.
	sources := a.page("GET", "/settings/sources", nil, 200).Body.String()
	for _, want := range []string{`id="c-sources-nyaa"`, `id="c-sources-idx"`, "idx (Fake Indexer)", "Indexer API key",
		"/settings/credentials/sources.idx.api_key"} {
		if !strings.Contains(sources, want) {
			t.Errorf("Release sources lacks %q", want)
		}
	}
	if n := strings.Count(sources, `id="c-sources-nyaa"`); n != 1 {
		t.Errorf("%d elements with the id c-sources-nyaa, want 1", n)
	}
	for _, not := range []string{`id="c-anilist"`, `id="c-lists-myanimelist"`, "Anime lists", `id="c-sources-nyaa"`, `id="c-sources-idx"`, "Release sources</h2>",
		`id="c-client-transmission"`} {
		if strings.Contains(mainOf(t, body), not) {
			t.Errorf("Overview still has %q", not)
		}
	}
}

// The frozen integrations (docs/adr/0006-simple-to-run.md §6) all appear in the collapsed
// "More integrations" section: the configured ones as cards, the rest as add forms, each
// on the page of its kind.
func TestMoreIntegrationsListsAllFive(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	// The list kind's are on Lists, the source kind's on Release sources, the
	// clients' on Download client; Overview keeps none of the five.
	for page, kinds := range map[string][2][]string{
		listsPath: {
			{
				`id="c-lists-myanimelist"`, "Add MyAnimeList (another account)", // configured: a card and a form for another
				`id="add-lists-kitsu"`, // not configured: an add form
			},
			{"Transmission", "Deluge", "AnimeTosho"},
		},
		sourcesPagePath: {
			{"AnimeTosho"}, // not enabled: an add entry
			{"Transmission", "Deluge", "Kitsu", "MyAnimeList"},
		},
		clientPath: {
			{
				`id="c-client-transmission"`, // configured: a card
				`id="add-client-deluge"`,     // not configured: an add form
			},
			{"Kitsu", "MyAnimeList", "AnimeTosho"},
		},
	} {
		_, section, ok := strings.Cut(mainOf(t, a.page("GET", page, nil, 200).Body.String()), `id="more-integrations"`)
		if !ok {
			t.Fatalf("%s: no More integrations section", page)
		}
		if strings.Contains(section, "in a later version") {
			t.Errorf("%s: More integrations still promises a form", page)
		}
		for _, want := range kinds[0] {
			if !strings.Contains(section, want) {
				t.Errorf("%s: More integrations lacks %q", page, want)
			}
		}
		for _, not := range kinds[1] {
			if strings.Contains(section, not) {
				t.Errorf("%s: More integrations has %q", page, not)
			}
		}
	}
	// Overview lists the configured ones as table rows only.
	if overview := mainOf(t, a.page("GET", overviewPath, nil, 200).Body.String()); strings.Contains(overview, `id="more-integrations"`) ||
		overviewRowOf(overview, "/settings/client#c-client-transmission") == "" {
		t.Errorf("Overview has a More integrations section or no Transmission row:\n%s", overview)
	}
}

func TestConnectionsAddMenuListsWhatIsNotConfigured(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	// The lists, sources and clients that can be added are on their own
	// pages; Jellyfin has its own form: Overview has nothing left to add.
	if body := mainOf(t, a.page("GET", "/settings", nil, 200).Body.String()); strings.Contains(body, `id="add"`) {
		t.Errorf("Overview has an Add menu:\n%s", body)
	}
	_, menu, ok := strings.Cut(a.page("GET", clientPath, nil, 200).Body.String(), `id="add"`)
	if !ok {
		t.Fatal("no Add menu on Download client")
	}
	menu, _, _ = strings.Cut(menu, `id="more-integrations"`)
	// The menu's first sentence names the client it replaces; the entries follow it.
	head, menu, ok := strings.Cut(menu, "downloaded twice.</p>")
	if !ok || !strings.Contains(head, "Adding a client replaces Transmission.") {
		t.Errorf("Download client's Add menu does not say it replaces Transmission:\n%s", head)
	}
	if strings.Contains(menu, "in a later version") {
		t.Errorf("Download client's Add menu still promises a form:\n%s", menu)
	}
	// qBittorrent and the built-in client keep their own forms: a line, no generic form.
	for _, want := range []string{"qBittorrent", "The default client.", "It asks for:"} {
		if !strings.Contains(menu, want) {
			t.Errorf("Download client's Add menu lacks %q:\n%s", want, menu)
		}
	}
	for _, not := range []string{"Transmission", "Deluge", "nyaa", "Kitsu", "MyAnimeList", "AnimeTosho", "SubsPlease", "Torznab"} {
		if strings.Contains(menu, not) {
			t.Errorf("Download client's Add menu offers %q, which is configured, frozen or not a client", not)
		}
	}
}

// Connections and the wizard's list step show no config file snippet and no command: an
// integration is added with its form.
func TestConnectionsShowNoSnippetOrCommand(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	for _, path := range []string{"/settings", "/setup?step=2"} {
		body := mainOf(t, a.page("GET", path, nil, 200).Body.String())
		for _, not := range []string{"[[lists]]", "[[sources]]", "[client]", "[animetosho]", "settings set", "<pre><code>"} {
			if strings.Contains(body, not) {
				t.Errorf("%s shows %q", path, not)
			}
		}
	}
}

func TestConnectionTestButtons(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	a.cfg.Client = nil // qBittorrent, the default
	a.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{{Name: "qbittorrent login", Status: doctor.Fail, Detail: "connection refused", Hint: "Nothing answers."}}}
	}
	body := a.page("GET", "/settings", nil, 200).Body.String() + a.page("GET", clientPath, nil, 200).Body.String()
	if !strings.Contains(body, "Still needed: the address of the web interface") {
		t.Error("a qBittorrent without an address does not say what is missing")
	}
	body += a.page("GET", "/settings/sources", nil, 200).Body.String() + a.page("GET", notificationsPath, nil, 200).Body.String()
	for _, group := range []string{"qbittorrent", "notify", "sources.idx"} {
		want := `hx-post="/settings/connections/test/` + group + `"`
		if !strings.Contains(body, want) {
			t.Errorf("no test button for %s", group)
		}
	}

	// With htmx the answer is the result block alone, and it reads in words.
	rec := hxPost(a.env, "/settings/connections/test/qbittorrent")
	out := rec.Body.String()
	if strings.Contains(out, "<html") || !strings.Contains(out, `class="alert bad"`) || !strings.Contains(out, "connection refused") ||
		!strings.Contains(out, "Nothing answers.") {
		t.Errorf("htmx answer:\n%s", out)
	}
	// An adapter's own check runs with the credentials in use: no key fails, the right one passes.
	if out := hxPost(a.env, "/settings/connections/test/sources.idx").Body.String(); !strings.Contains(out, `class="alert bad"`) ||
		!strings.Contains(out, "no API key") {
		t.Errorf("idx without a key:\n%s", out)
	}
	a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {leakMark + "-good-key"}})
	if out := hxPost(a.env, "/settings/connections/test/sources.idx").Body.String(); !strings.Contains(out, "The test passed.") {
		t.Errorf("idx with the key:\n%s", out)
	}
	// Without htmx the whole page is the answer, with the result in the card: Release sources
	// for a source.
	page := a.page("POST", "/settings/connections/test/sources.idx", url.Values{}, 200).Body.String()
	if !strings.Contains(page, "<html") || !strings.Contains(page, `id="c-sources-idx"`) || !strings.Contains(page, "The test passed.") ||
		!strings.Contains(page, "<h1>Release sources</h1>") {
		t.Errorf("page answer:\n%s", page)
	}
	a.page("POST", "/settings/connections/test/nowhere", url.Values{}, http.StatusNotFound)
}

// A token pasted on a second AniList account is stored as the OAuth record; its connection
// test reads the access token out of it.
func TestSecondAniListAccountPasteThenTest(t *testing.T) {
	t.Parallel()
	a := newAdapterEnv(t)
	f := newFakeAniList(t)
	f.users["work-token"] = "workuser"
	a.cfg.Lists = []map[string]any{{"type": "anilist", "name": "work", "url": f.srv.URL + "/graphql"}}
	loc := a.post("/settings/credentials/lists.work.token/oauth/paste", url.Values{"flow": {"pin"}, "value": {"work-token"}})
	if !strings.Contains(loc, "msg=Connected") {
		t.Fatalf("paste: %s", loc)
	}
	if out := hxPost(a.env, "/settings/connections/test/lists.work").Body.String(); !strings.Contains(out, "The test passed.") {
		t.Errorf("connection test:\n%s", out)
	}
}

// A qBittorrent that does not answer: the hint leads, the raw error and the checks not run
// (once) are in the closed block.
func TestConnectionTestHintLeads(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	a.cfg.Client = nil
	const hint = "Nothing answers at http://127.0.0.1:8080. Is qBittorrent running, and is its web interface on?"
	a.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{
			{Name: "qbittorrent login", Status: doctor.Fail, Hint: hint,
				Detail: `qbittorrent: login: Post "http://127.0.0.1:8080/api/v2/auth/login": dial tcp 127.0.0.1:8080: connect: connection refused`},
			{Name: "qbittorrent category", Status: doctor.Skip, Detail: "not logged in"},
			{Name: "path mapping", Status: doctor.Skip, Detail: "not logged in"},
		}}
	}
	for _, body := range []string{
		hxPost(a.env, "/settings/connections/test/qbittorrent").Body.String(),
		a.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200).Body.String(),
	} {
		head, _, ok := strings.Cut(body, "<details>\n  <summary>All checks</summary>")
		if !ok || !strings.Contains(head, hint) || strings.Contains(head, "dial tcp") {
			t.Errorf("want the hint before the closed block and no raw error outside it:\n%s", body)
		}
		if n := strings.Count(body, "not logged in"); n > 1 || !strings.Contains(body, "2 checks not run") {
			t.Errorf(`"not logged in" %d times, want the checks not run once:\n%s`, n, body)
		}
	}
}

func TestConnectionTestDetailIsCollapsed(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	a.cfg.Client = nil
	a.srv.o.QBitTest = func(context.Context) *doctor.Report {
		return &doctor.Report{Results: []doctor.Result{
			{Name: "qbittorrent login", Status: doctor.Pass, Detail: "logged in", Hint: ""},
			{Name: "qbittorrent version", Status: doctor.Fail, Detail: "too old"},
		}}
	}
	// The problem in words is in sight (a failure without a hint says the test failed); every
	// check with its detail sits in a collapsed block.
	out := hxPost(a.env, "/settings/connections/test/qbittorrent").Body.String()
	open, problem, check := strings.Index(out, "<details>"), strings.Index(out, "The test failed."), strings.Index(out, "logged in")
	if open < 0 || problem < 0 || problem > open || check < open || strings.Index(out, "too old") < open || !strings.Contains(out, "<table") {
		t.Errorf("want the problem before a collapsed table of every check:\n%s", out)
	}
	// The credential audit is a collapsed block of System.
	a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}})
	body := a.page("GET", systemPath, nil, 200).Body.String()
	if !strings.Contains(body, "<summary>Recent changes</summary>") {
		t.Errorf("no collapsed audit:\n%s", body)
	}
}

func TestCardFormsComeBackToTheirCardOrWizardStep(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	loc := a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}})
	if !strings.HasPrefix(loc, "/settings/sources?") || !strings.HasSuffix(loc, "#c-sources-idx") {
		t.Errorf("card form: %q", loc)
	}
	loc = a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}, "return": {"/setup?step=2"}})
	if !strings.HasPrefix(loc, "/setup?") || !strings.Contains(loc, "step=2") || strings.Contains(loc, "connections") {
		t.Errorf("wizard form: %q", loc)
	}
	for _, evil := range []string{"//evil.example/x", "https://evil.example", "/setup?step=2&x=1", "/settings/system"} {
		loc = a.post("/settings/credentials/sources.idx.api_key", url.Values{"value": {"k"}, "return": {evil}})
		if !strings.HasPrefix(loc, "/settings/sources?") {
			t.Errorf("return %q was followed: %q", evil, loc)
		}
	}
	// A client's card comes back to Download client.
	loc = a.post("/settings/credentials/client.transmission.password", url.Values{"value": {"pw"}})
	if !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-client-transmission") {
		t.Errorf("client card form: %q", loc)
	}
	loc = a.post("/settings/credentials/client.transmission.password", url.Values{"value": {"pw"}, "return": {"/setup?step=3"}})
	if !strings.HasPrefix(loc, "/setup?") || !strings.Contains(loc, "step=3") {
		t.Errorf("client card form from the wizard: %q", loc)
	}
	e := newEnv(t)
	if loc := e.post("/settings/connections/qbittorrent", qbitCardForm()); !strings.HasPrefix(loc, clientPath+"?") || !strings.HasSuffix(loc, "#c-qbittorrent") {
		t.Errorf("qBittorrent card form: %q", loc)
	}
}

// Download client is a Settings page of its own: the client's card with its form.
func TestDownloadClientPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	main := mainOf(t, e.page("GET", clientPath, nil, 200).Body.String())
	for _, want := range []string{
		"<h1>Download client</h1>", `<a href="/settings/client" aria-current="page">Download client</a>`,
		`id="c-qbittorrent"`, `name="qbittorrent_category"`, "Folder mapping", `name="path_local"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("Download client lacks %q:\n%s", want, main)
		}
	}
	if strings.Contains(main, `action="/settings/connections/builtin`) {
		t.Error("Download client shows the built-in card with qBittorrent configured")
	}

	b := chosenBuiltinEnv(t)
	main = mainOf(t, b.page("GET", clientPath, nil, 200).Body.String())
	if !strings.Contains(main, `action="/settings/connections/builtin#`) ||
		strings.Contains(main, `name="qbittorrent_category"`) {
		t.Errorf("with the built-in client, Download client does not show its card alone:\n%s", main)
	}
}

// The wizard offers only the core integrations: the frozen ones (docs/adr/0006-simple-to-run.md
// §6) are not offered in setup, so none of their cards or add entries appear on a step. Step 2
// offers AniList only (decision 5): its card, no Add menu, a link to the Lists page.
func TestWizardOffersNoFrozenIntegrations(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	step2 := mainOf(t, a.page("GET", "/setup?step=2", nil, 200).Body.String())
	for _, not := range []string{`id="c-lists-myanimelist"`, `id="c-lists-kitsu"`, "<strong>Kitsu</strong>", "integrationform", "Add an integration"} {
		if strings.Contains(step2, not) {
			t.Errorf("step 2 offers %q", not)
		}
	}
	if !strings.Contains(step2, `id="c-anilist"`) || !strings.Contains(step2, `href="/settings/lists"`) {
		t.Errorf("step 2 lacks the AniList card or the link to the Lists page:\n%s", step2)
	}
	step3 := a.page("GET", "/setup?step=3", nil, 200).Body.String()
	for _, not := range []string{`id="c-client-transmission"`, "deluge&#34;", "transmission&#34;"} {
		if strings.Contains(step3, not) {
			t.Errorf("step 3 offers frozen %q", not)
		}
	}
	if strings.Contains(step3, "Use another client") {
		t.Error("step 3 still has the hand-written client hint")
	}
}

// Every Settings tab titles its page with its own name: the page "Settings" opens is
// headed "Overview", not "Settings".
func TestOverviewTabHeadingIsItsName(t *testing.T) {
	t.Parallel()
	a := connectionsEnv(t)
	body := a.page("GET", "/settings", nil, 200).Body.String()
	if !strings.Contains(body, "<h1>Overview</h1>") || !strings.Contains(body, "<title>Overview") {
		t.Errorf("the Overview page has no Overview heading and title:\n%s", body)
	}
	if strings.Contains(body, "<h1>Settings</h1>") {
		t.Errorf("the Overview page is headed Settings:\n%s", body)
	}
}

// overviewRow is the table row of Overview that links to href, "" when there is none.
func overviewRowOf(body, href string) string {
	for _, tr := range regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(body, -1) {
		if strings.Contains(tr, `href="`+href+`"`) {
			return tr
		}
	}
	return ""
}

// Overview is a status page: one table row per configured service with the badge of its
// last test, its test and a link to its card; no panel, card or chip row is left.
func TestOverviewIsAStatusTable(t *testing.T) {
	t.Parallel()
	e := qbitEnv(t, doctor.Fail)
	e.post("/settings/credentials/notify.ntfy.url", url.Values{"value": {"https://ntfy.example/topic"}})
	e.page("POST", "/settings/connections/test/qbittorrent", url.Values{}, 200) // the last test failed
	page := e.page("GET", overviewPath, nil, 200).Body.String()
	body := mainOf(t, page)
	if !strings.Contains(body, "<h1>Overview</h1>") || !strings.Contains(body, `<table class="stack-sm">`) {
		t.Fatalf("Overview is no status table:\n%s", body)
	}
	if strings.Contains(page, `nav class="chips"`) || strings.Contains(body, `<section class="panel"`) {
		t.Errorf("Overview still has a chip row or a panel:\n%s", body)
	}
	for _, c := range []struct{ href, name, open, badge string }{
		{"/settings/lists#c-anilist", "AniList", "Open Lists", "not set up"},
		{"/settings/client#c-qbittorrent", "qBittorrent", "Open Download client", badgeFailing},
		{"/settings/sources#c-sources-nyaa", "nyaa", "Open Release sources", badgeConfig}, // never tested
		{"/settings/notifications#c-notify", "Notifications", "Open Notifications", badgeConfig},
	} {
		row := overviewRowOf(body, c.href)
		if row == "" {
			t.Errorf("no row links to %s:\n%s", c.href, body)
			continue
		}
		for _, want := range []string{c.name, c.open, c.badge} {
			if !strings.Contains(row, want) {
				t.Errorf("the row of %s lacks %q:\n%s", c.name, want, row)
			}
		}
	}
	if row := overviewRowOf(body, "/settings/client#c-qbittorrent"); !strings.Contains(row, `hx-post="/settings/connections/test/qbittorrent"`) ||
		!strings.Contains(row, `hx-target="#test-c-qbittorrent"`) || !strings.Contains(row, `id="test-c-qbittorrent"`) {
		t.Errorf("the qBittorrent row has no test swapping its result:\n%s", row)
	}
	// Below the table: Run all checks and the mode line; the only forms are the tests.
	for _, want := range []string{`<a href="/doctor">Run all checks</a>`, `id="mode"`, `href="/settings/downloads#dry-run"`} {
		if !strings.Contains(body, want) {
			t.Errorf("Overview lacks %q", want)
		}
	}
	for _, f := range regexp.MustCompile(`(?s)<form\b.*?</form>`).FindAllString(body, -1) {
		if !strings.Contains(f, `action="/settings/connections/test/`) {
			t.Errorf("a form other than a test:\n%s", f)
		}
	}
	// With htmx the test from a row answers the result block alone.
	if out := hxPost(e, "/settings/connections/test/qbittorrent").Body.String(); strings.Contains(out, "<html") ||
		strings.Contains(out, "<h1") || !strings.Contains(out, "connection refused") {
		t.Errorf("htmx answer:\n%s", out)
	}
}

// With nothing configured Overview sends to the setup.
func TestOverviewEmptySendsToSetup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.srv.o.Instances = func(context.Context) []provider.Instance { return nil }
	body := mainOf(t, e.page("GET", overviewPath, nil, 200).Body.String())
	if !strings.Contains(body, emptyHelp("No service is set up.")) || !strings.Contains(body, `<a class="btn" href="/setup">Run the setup</a>`) ||
		strings.Contains(body, "<table") {
		t.Errorf("an empty Overview:\n%s", body)
	}
}

// One primary button per form, the save; the checkboxes beside their labels.
func TestConnectionsButtonsAndChecks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", "/settings", nil, 200).Body.String()) + mainOf(t, e.page("GET", clientPath, nil, 200).Body.String()) +
		mainOf(t, e.page("GET", sourcesPagePath, nil, 200).Body.String())
	primary := regexp.MustCompile(`class="[^"]*\bprimary\b`)
	want := map[string]int{"/settings/connections/qbittorrent#": 0, "/sources/nyaa#": 0, "/sources/subsplease#": 0, "/sources/animetosho#": 0, "/sources/torznab#c-sources-torznab-new": 0}
	for _, f := range regexp.MustCompile(`(?s)<form\b.*?</form>`).FindAllString(body, -1) {
		n := len(primary.FindAllString(f, -1))
		if n > 1 {
			t.Errorf("a form has %d primary buttons:\n%s", n, f)
		}
		for k := range want {
			if strings.Contains(f, k) {
				want[k] += n
			}
		}
	}
	for k, n := range want {
		if n != 1 {
			t.Errorf("form %s has %d primary buttons, want 1", k, n)
		}
	}
	for i := 0; ; {
		j := strings.Index(body[i:], `<input type="checkbox"`)
		if j < 0 {
			break
		}
		i += j
		k := strings.LastIndex(body[:i], "<label")
		if k < 0 || !strings.HasPrefix(body[k:], `<label class="check"`) || strings.Contains(body[k:i], "</label>") {
			t.Errorf("a checkbox outside label.check: %s", body[i:min(i+80, len(body))])
		}
		i++
	}
}

// The notification credentials are one form with one Save, which stores every typed value.
func TestNotifyCredentialsOneForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", notificationsPath, nil, 200).Body.String())
	var form string
	for _, f := range regexp.MustCompile(`(?s)<form\b.*?</form>`).FindAllString(body, -1) {
		if strings.Contains(f, `name="notify.ntfy.url"`) {
			if form != "" {
				t.Fatal("two forms take the ntfy URL")
			}
			form = f
		}
		if strings.Contains(f, `action="/settings/credentials/notify.`) && !strings.Contains(f, "/clear") {
			t.Errorf("a notification credential has its own Save:\n%s", f)
		}
	}
	for _, k := range []string{"notify.ntfy.token", "notify.discord.url", "notify.webhook.url", "notify.webhook.token", `name="on_added"`} {
		if !strings.Contains(form, k) {
			t.Errorf("the notification form lacks %s", k)
		}
	}
	if n := strings.Count(form, "<button"); n != 1 || !strings.Contains(form, "Save notification settings") {
		t.Errorf("the notification form has %d buttons:\n%s", n, form)
	}
	loc := e.post("/settings/connections/notify-events", url.Values{
		"notify.ntfy.url": {"https://ntfy.example/topic"}, "notify.discord.url": {"https://discord.example/hook"}, "on_failed": {"1"}})
	if !strings.Contains(loc, "saved") || !strings.HasPrefix(loc, notificationsPath+"?") || !strings.HasSuffix(loc, "#c-notify") {
		t.Errorf("redirect %q", loc)
	}
	for k, v := range map[string]string{"notify.ntfy.url": "https://ntfy.example/topic", "notify.discord.url": "https://discord.example/hook"} {
		if got, _ := e.srv.o.Secrets.Get(t.Context(), k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// A bad value stores nothing, the events included.
	loc = e.post("/settings/connections/notify-events", url.Values{"notify.webhook.url": {"not a url"}, "on_added": {"1"}})
	if !strings.Contains(loc, "err=") || !strings.HasPrefix(loc, notificationsPath+"?") || !strings.HasSuffix(loc, "#c-notify") {
		t.Errorf("redirect %q", loc)
	}
	if got, _ := e.srv.o.Secrets.Get(t.Context(), "notify.webhook.url"); got != "" {
		t.Errorf("a refused value was stored: %q", got)
	}
}
