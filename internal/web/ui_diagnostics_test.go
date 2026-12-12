// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The diagnostics section (docs/adr/0006-simple-to-run.md §8): the hub and its pages are always
// served and linked from the footer; engine details on the default pages are collapsed blocks.

func hasLink(body, href string) bool { return strings.Contains(body, `href="`+href+`"`) }

func TestNavAndFooter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, path := range []string{"/", "/series", "/calendar", "/season", "/settings", "/settings/system", "/settings/quality", "/settings/downloads"} {
		body := e.page("GET", path, nil, 200).Body.String()
		_, nav, _ := strings.Cut(body, `aria-label="Main"`)
		nav, _, _ = strings.Cut(nav, "</nav>")
		for _, want := range []string{"/", "/series", "/calendar", "/season", "/settings"} {
			if !hasLink(nav, want) {
				t.Errorf("%s: nav lacks %s", path, want)
			}
		}
		for _, gone := range []string{"/runs", "/plan", "/doctor", "/rules", "/groups", "/diagnostics"} {
			if hasLink(nav, gone) {
				t.Errorf("%s: nav links %s", path, gone)
			}
		}
		_, footer, _ := strings.Cut(body, "<footer>")
		if !hasLink(footer, "/diagnostics") {
			t.Errorf("%s: the footer does not link the diagnostics hub", path)
		}
	}
	// The Settings tabs.
	body := e.page("GET", "/settings/system", nil, 200).Body.String()
	for _, w := range []string{"Overview", "Lists", "Download client", "Release sources", "Library", "Notifications", "What to download", "Quality", "System"} {
		if !strings.Contains(body, ">"+w+"</a>") {
			t.Errorf("settings tabs lack %q", w)
		}
	}
	// "Settings" stays highlighted on the pages behind its tabs.
	for _, path := range []string{"/settings/quality", "/settings/downloads", "/settings", "/settings/system"} {
		body := e.page("GET", path, nil, 200).Body.String()
		if !strings.Contains(body, `<a href="/settings" aria-current="page">Settings</a>`) {
			t.Errorf("%s: Settings not highlighted", path)
		}
	}
}

// With the default config an admin session reaches the hub; there is no switch to turn on.
func TestDiagnosticsHubForAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	cookieV, _ := a.login()
	rec := a.do("GET", "/diagnostics", "", cookie(cookieV))
	a.want(rec, 200)
	for _, p := range diagnosticsPages {
		if !hasLink(rec.Body.String(), p.Href) {
			t.Errorf("the hub does not link %s", p.Href)
		}
	}
}

func TestDiagnosticsRoutesAreServed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	for _, p := range []string{"/settings/gates", "/diagnostics", "/diagnostics/activity", "/doctor", "/runs", "/runs/1", "/plan", "/rules",
		"/rules/new", "/groups", "/plan/panel", "/releases/pin?infohash=" + evilHash} {
		e.page("GET", p, nil, 200)
	}
	e.page("POST", "/series/130003/aliases", url.Values{"title": {"Bocchi"}}, 303)
	var st map[string]any
	e.do("GET", "/api/settings", nil, 200, &st)
	if _, ok := st["diagnostics"]; ok {
		t.Errorf("GET /api/settings still has the field: %v", st)
	}
}

func TestAdvancedPageSections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/system", nil, 200).Body.String()
	for _, w := range []string{`<details id="tuning">`, `name="anilist_sync"`, `name="feed_interval"`, `name="backfill"`, `name="track"`} {
		if !strings.Contains(body, w) {
			t.Errorf("Advanced lacks %q", w)
		}
	}
	// What to download and Quality took these over, Library took organise.
	for _, w := range []string{`id="upgrades"`, `name="stall_timeout"`, `name="wanted_grace"`, `id="organise"`} {
		if strings.Contains(mainOf(t, body), w) {
			t.Errorf("System still has %q", w)
		}
	}
	if strings.Contains(body, "diagnostics mode") {
		t.Error("Advanced still offers the diagnostics switch")
	}
	// General (the Connections tab) never carries them.
	if body := e.page("GET", "/settings", nil, 200).Body.String(); strings.Contains(body, `name="stall_timeout"`) {
		t.Error("the General page shows tuning options")
	}
}

func TestDashboardSections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	body := e.page("GET", "/", nil, 200).Body.String()
	for _, gone := range []string{`id="runs"`, `id="unidentified"`} {
		if strings.Contains(body, gone) {
			t.Errorf("dashboard still has %s", gone)
		}
	}
	if unid := e.page("GET", "/diagnostics/unidentified", nil, 200).Body.String(); !strings.Contains(unid, `id="unidentified"`) || !strings.Contains(unid, "/releases/pin?infohash=") {
		t.Errorf("unidentified page:\n%s", unid)
	}
	e.page("GET", "/diagnostics/conflicts", nil, 200)
	hub := e.page("GET", "/diagnostics", nil, 200).Body.String()
	for _, l := range []string{`href="/diagnostics/unidentified"`, `href="/diagnostics/conflicts"`} {
		if !strings.Contains(hub, l) {
			t.Errorf("hub lacks %s", l)
		}
	}
	for _, w := range []string{"Downloading", `action="/plan/run"`, `href="/plan"`} {
		if !strings.Contains(body, w) {
			t.Errorf("dashboard lacks %q", w)
		}
	}
	// The live panel refreshes every 5 s, so it carries no collapsed block that would close.
	if live := e.page("GET", "/ui/live", nil, 200).Body.String(); strings.Contains(live, "<details") || !strings.Contains(live, "Downloading") {
		t.Errorf("live panel:\n%s", live)
	}
}

func TestSeriesSections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	body := e.page("GET", "/series/130003?tab=settings", nil, 200).Body.String()
	if !hasLink(body, "/groups?series=130003") {
		t.Error("link /groups?series=130003 missing")
	}
	if body := e.page("GET", "/series/130003?tab=details", nil, 200).Body.String(); !strings.Contains(body, `id="ids"`) {
		t.Error("details lack the IDs")
	}
	// What a household needs is in sight.
	for tab, ids := range map[string][]string{"": {"episodes", "download"}, "settings": {"actions"}} {
		body := e.page("GET", "/series/130003?tab="+tab, nil, 200).Body.String()
		for _, id := range ids {
			if !strings.Contains(body, `<section class="panel" id="`+id+`">`) {
				t.Errorf("section %s missing on tab %q", id, tab)
			}
		}
	}
}

func TestSeriesConflictsHoldingPlanningStayVisible(t *testing.T) {
	t.Parallel()
	var cs = []api.ConflictView{{ID: 1, Hold: true}, {ID: 2}, {ID: 3, Hold: true}}
	got := holdingConflicts(cs)
	if len(got) != 2 || got[0].ID != 1 || got[1].ID != 3 {
		t.Errorf("holdingConflicts = %+v", got)
	}
}

// No "Date from" disclosure: a projected date says "estimated date" in the entry's muted line.
func TestCalendarDateFromCollapsed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	next := testNow.Add(48 * time.Hour)
	if err := e.st.UpsertSeries(t.Context(), store.Series{ID: 154587, TitleRomaji: "Sousou no Frieren", Format: "TV",
		AiringStatus: "RELEASING", Episodes: ptr(6), NextAiringEp: ptr(5), NextAiringAt: &next, ListStatus: "CURRENT",
		Monitored: true, UpdatedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	body := e.page("GET", "/calendar", nil, 200).Body.String()
	if !strings.Contains(body, "not aired yet") {
		t.Fatalf("no entry on the calendar: %s", body)
	}
	if strings.Contains(body, "Date from") || strings.Contains(body, "<details") {
		t.Errorf("the calendar still has the Date from disclosure:\n%s", body)
	}
}

func TestSearchDetails(t *testing.T) {
	t.Parallel()
	m := newManualEnv(t)
	m.page("POST", "/series/130003/search", url.Values{"query": {"bocchi"}}, 303)
	body := m.page("GET", "/series/130003/search", nil, 200).Body.String()
	for _, w := range []string{"Requests sent", `action="/series/130003/search/pin"`, `action="/series/130003/grab"`} {
		if !strings.Contains(body, w) {
			t.Errorf("search page lacks %q", w)
		}
	}
}

// countToken returns how many times the token prefix appears in body.
func countToken(body string) int { return len(strings.Split(body, "mmr_")) - 1 }

// TestAdvancedTokens covers the Advanced page's API-tokens section: the list never
// shows a value or hash, create shows the new value exactly once, bad names and
// duplicates are shown on the page, revoke removes the token (and its value stops
// working), and the forms are CSRF-protected.
func TestAdvancedTokens(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	form := header("Content-Type", "application/x-www-form-urlencoded")
	post := func(body string) *httptest.ResponseRecorder {
		return a.do("POST", "/settings/tokens", "csrf_token="+url.QueryEscape(csrf)+"&"+body, form, cookie(c))
	}

	// A form without the CSRF token is refused.
	a.want(a.do("POST", "/settings/tokens", "name=alpha", form, cookie(c)), http.StatusForbidden)

	// A bad name is shown on the page (an HTML error, not JSON), and nothing is created.
	rec := post("name=" + url.QueryEscape("bad name"))
	a.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "1 to 64") || countToken(rec.Body.String()) != 0 {
		t.Errorf("bad name: %s", rec.Body.String())
	}

	// Create: the page renders and shows the new value exactly once.
	rec = post("name=alpha&scope=read")
	a.want(rec, http.StatusOK)
	body := rec.Body.String()
	created := regexp.MustCompile(`mmr_[A-Za-z0-9_-]+`).FindString(body)
	if created == "" || countToken(body) != 1 {
		t.Errorf("create: value shown %d times: %s", countToken(body), body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("create answer Cache-Control %q, want no-store", cc)
	}

	// A duplicate name is shown on the page, and nothing new is created.
	rec = post("name=alpha")
	a.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "already exists") || countToken(rec.Body.String()) != 0 {
		t.Errorf("duplicate: %s", rec.Body.String())
	}

	// The list shows the name and scope, never the value.
	body = a.do("GET", "/settings/system", "", cookie(c)).Body.String()
	if !strings.Contains(body, "alpha") || !strings.Contains(body, "API tokens") || countToken(body) != 0 {
		t.Errorf("list: %s", body)
	}
	if !strings.Contains(body, "<td data-label=\"Scope\">read</td>") || strings.Contains(body, HashToken(created)) {
		t.Errorf("list: want the scope and never the hash: %s", body)
	}

	// The created token authenticates until it is revoked.
	a.want(a.do("GET", "/api/auth/session", "", header("Authorization", "Bearer "+created)), http.StatusOK)

	// Revoke removes it: the button redirects back with a message, the list drops it, the value 401s.
	revoke := func(name string) *httptest.ResponseRecorder {
		return a.do("POST", "/settings/tokens/revoke", "csrf_token="+url.QueryEscape(csrf)+"&name="+url.QueryEscape(name), form, cookie(c))
	}
	rec = revoke("alpha")
	a.want(rec, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "msg=Revoked") {
		t.Errorf("revoke redirect %q", loc)
	}
	body = a.do("GET", "/settings/system", "", cookie(c)).Body.String()
	if strings.Contains(body, "alpha") || countToken(body) != 0 {
		t.Errorf("after revoke: %s", body)
	}
	if loc := revoke("alpha").Header().Get("Location"); !strings.Contains(loc, "err=") {
		t.Errorf("revoking a missing token: redirect %q, want an error", loc)
	}
	// A revoke without the CSRF token is refused.
	a.want(a.do("POST", "/settings/tokens/revoke", "name=alpha", form, cookie(c)), http.StatusForbidden)

	// Any valid name can be revoked from the page, ".." included (it would not survive a URL path).
	a.want(post("name=.."), http.StatusOK)
	a.want(revoke(".."), http.StatusSeeOther)
	if ts, err := a.st.ListAPITokens(t.Context()); err != nil || len(ts) != 0 {
		t.Errorf("tokens left after revoking: %v, %v", ts, err)
	}
	a.want(a.do("GET", "/api/auth/session", "", header("Authorization", "Bearer "+created)), http.StatusUnauthorized)
}

// TestAdvancedTokenCreatePlacement covers where the new value and the refusals appear: the
// value box leads the tokens panel and takes focus, a repeated POST (a reload) answers with a
// field error and no value, and a refused name stays in its field.
func TestAdvancedTokenCreatePlacement(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	form := header("Content-Type", "application/x-www-form-urlencoded")
	post := func(body string) *httptest.ResponseRecorder {
		return a.do("POST", "/settings/tokens", "csrf_token="+url.QueryEscape(csrf)+"&"+body, form, cookie(c))
	}

	rec := post("name=audit-2&scope=read")
	a.want(rec, http.StatusOK)
	body := rec.Body.String()
	value := regexp.MustCompile(`mmr_[A-Za-z0-9_-]+`).FindString(body)
	panel, box := strings.Index(body, `id="tokens"`), strings.Index(body, value)
	table := panel + strings.Index(body[max(panel, 0):], "<table") // the tokens table, not the backups one
	if value == "" || countToken(body) != 1 || panel < 0 || box < panel || box > table {
		t.Fatalf("value box not between the panel start and the table (%d, %d, %d), shown %d times", panel, box, table, countToken(body))
	}
	start := strings.LastIndex(body[:box], "<div")
	if tag := body[start:box]; !strings.Contains(tag, " autofocus") || !strings.Contains(tag, `tabindex="-1"`) || !strings.Contains(tag, "aria-labelledby") {
		t.Errorf("value box %q: want autofocus, tabindex and a name", tag)
	}
	// The copy feedback is a status region right after the button, not its label.
	if !strings.Contains(body, `data-copy-say="new-token-say" hidden title="Copy to clipboard">Copy</button> <span class="small" role="status" id="new-token-say"></span>`) {
		t.Error("value box has no copy button with its feedback element after it")
	}
	if strings.Contains(rec.Header().Get("Location"), "mmr_") || len(rec.Result().Cookies()) != 0 {
		t.Error("value leaked into a redirect or cookie")
	}

	// The same POST again (a reload): 200, no second token, the value gone, the name field marked.
	rec = post("name=audit-2&scope=read")
	a.want(rec, http.StatusOK)
	body = rec.Body.String()
	if countToken(body) != 0 || strings.Contains(body, value) {
		t.Error("repeated POST shows a token value")
	}
	if ts, err := a.st.ListAPITokens(t.Context()); err != nil || len(ts) != 1 {
		t.Errorf("tokens after the repeat: %v, %v", ts, err)
	}
	for _, want := range []string{`value="audit-2"`, `aria-invalid="true"`, `err-name token-name-hint`,
		`id="err-name">A token named audit-2 already exists. The value of a token is shown only once, when it is created.`} {
		if !strings.Contains(body, want) {
			t.Errorf("repeat: missing %q", want)
		}
	}

	// A name with a space comes back typed, marked and linked.
	rec = post("name=" + url.QueryEscape("bad name"))
	a.want(rec, http.StatusOK)
	body = rec.Body.String()
	for _, want := range []string{`value="bad name"`, `aria-invalid="true"`, `err-name token-name-hint`, `id="err-name">The name must be`, ` autofocus`} {
		if !strings.Contains(body, want) {
			t.Errorf("bad name: missing %q", want)
		}
	}

	// The input carries the pattern and the hint it points to.
	body = a.do("GET", "/settings/system", "", cookie(c)).Body.String()
	for _, want := range []string{`pattern="[A-Za-z0-9._][A-Za-z0-9._\-]*"`, `aria-describedby="token-name-hint"`, `id="token-name-hint">Letters, digits, . _ -`} {
		if !strings.Contains(body, want) {
			t.Errorf("form: missing %q", want)
		}
	}
	if strings.Contains(body, "autofocus") {
		t.Error("plain page has an autofocus")
	}
}

func TestLocalPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/":                     true,
		"/series?status=x":      true,
		"/diagnostics/runs":     true,
		"":                      false,
		"series":                false,
		"//evil.example":        false,
		"/\\evil.example":       false,
		"/a\\b":                 false,
		"/a\r\nb":               false,
		"https://evil.example/": false,
	} {
		if got := localPath(p); got != want {
			t.Errorf("localPath(%q) = %v, want %v", p, got, want)
		}
	}
}
