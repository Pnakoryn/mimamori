// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const evilHash = "0123456789abcdef0123456789abcdef01234567"

// seedUI adds a finished run with decisions, an unmapped folder and a download.
func seedUI(t *testing.T, e *env) {
	t.Helper()
	ctx := context.Background()
	st := e.st
	id, err := st.StartRun(ctx, "run", true, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRelease(ctx, store.Release{InfoHash: evilHash, Source: "nyaa", Title: "[Grp] <script>alert(1)</script> - 01",
		FirstSeen: testNow}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDecisions(ctx, []store.Decision{
		{RunID: id, InfoHash: evilHash, Verdict: store.VerdictRejected, Reasons: []string{"no series matched"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(ctx, id, testNow.Add(time.Minute), orchestrator.Stats{Picks: 2}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertLibraryFolder(ctx, store.LibraryFolder{Path: "Frieren (2023)", Method: store.FolderNone,
		Suggestion: ptr(int64(154587)), Confidence: 0.7, ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertDownload(ctx, store.Download{InfoHash: "aa", SeriesID: ptr(int64(130003)), EpFrom: ptr(3), EpTo: ptr(3),
		State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) page(method, target string, form url.Values, wantStatus int) *httptest.ResponseRecorder {
	e.t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, target, rec.Code, wantStatus, rec.Body.String())
	}
	return rec
}

func TestUIPagesRender(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	e.cfg.Mode = config.ModeDryRun
	for _, c := range []struct {
		path string
		want []string
	}{
		{"/", []string{"Dry run is on", "Bocchi the Rock!", "Frieren (2023)", "downloading", `hx-get="/ui/live"`}},
		{"/diagnostics/unidentified", []string{"Unidentified releases", "no series matched", "&lt;script&gt;alert(1)&lt;/script&gt;"}},
		{"/ui/live", []string{`id="live"`, "Downloading"}},
		{"/series?status=all&view=table", []string{"Bocchi the Rock!", "Sousou no Frieren", `<span class="badge wanted">9</span>`}},
		{"/series?q=frieren", []string{"Sousou no Frieren", "1 of 2 series"}},
		{"/series?wanted=1&monitored=yes&status=watching", []string{"Bocchi the Rock!"}},
		{"/series/130003", []string{"Bocchi the Rock!", `class="ep present`, `class="ep wanted`}},
		{"/series/130003?tab=settings", []string{"Add alias"}},
		{"/series/130003?tab=details", []string{"Why was this picked or skipped?", `name="series" value="130003"`}},
		{"/series/154587", []string{"Sousou no Frieren"}},
		{"/series/154587?tab=settings", []string{"Frieren (2023) (best guess)"}},
		{"/folders", []string{"Frieren (2023)"}},
		{"/folders?path=Frieren+%282023%29", []string{"Use a folder for a series", "<option value=\"154587\" selected>"}},
		{"/releases/pin?infohash=" + evilHash, []string{"Pin release", "&lt;script&gt;"}},
		{"/runs", []string{"#1", "ok"}},
		{"/runs/1", []string{"Run #1", "picks", `name="run" value="1"`}},
		{"/decisions?run=1", []string{"Run #1", "no series matched", "unidentified", "&lt;script&gt;alert(1)&lt;/script&gt;", "Pin…"}},
		{"/plan", []string{"Preview", "Check now"}},
		{"/doctor", []string{"All checks passed", "config"}},
		{"/static/app.css", []string{"episode grid", "Episode grid"}},
		{"/static/htmx.min.js", []string{"htmx"}},
	} {
		rec := e.page("GET", c.path, nil, 200)
		body := rec.Body.String()
		for _, w := range c.want {
			if c.path == "/static/app.css" {
				break
			}
			if !strings.Contains(body, w) {
				t.Errorf("GET %s: missing %q in\n%s", c.path, w, body)
			}
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("GET %s: CSP %q", c.path, csp)
			}
			if strings.Contains(body, "http://") || strings.Contains(body, "https://cdn") {
				t.Errorf("GET %s references an external URL", c.path)
			}
		}
	}
	e.page("GET", "/series/999", nil, 404)
	e.page("GET", "/series/abc", nil, 400)
	e.page("GET", "/runs/99", nil, 404)
}

func TestUIForms(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	ctx := context.Background()
	post := func(target string, v url.Values) string {
		t.Helper()
		rec := e.page("POST", target, v, http.StatusSeeOther)
		return rec.Header().Get("Location")
	}

	loc := post("/series/130003/aliases", url.Values{"title": {"Bocchi"}})
	if !strings.HasPrefix(loc, "/series/130003?") || !strings.Contains(loc, "msg=Alias+added") {
		t.Errorf("alias redirect %q", loc)
	}
	if as, _ := e.srv.ed.ListAliases(ctx, 130003); len(as) != 1 || as[0] != "Bocchi" {
		t.Errorf("aliases %v", as)
	}
	if e.run.reloads != 1 {
		t.Errorf("reloads %d", e.run.reloads)
	}
	if loc = post("/series/130003/aliases", url.Values{"title": {"!!!"}}); !strings.Contains(loc, "err=") {
		t.Errorf("invalid alias redirect %q", loc)
	}
	rec := e.page("GET", "/series/130003?tab=settings", nil, 200)
	if !strings.Contains(rec.Body.String(), "Bocchi") {
		t.Error("alias not listed")
	}
	post("/series/130003/aliases/delete", url.Values{"title": {"Bocchi"}})
	if as, _ := e.srv.ed.ListAliases(ctx, 130003); len(as) != 0 {
		t.Errorf("aliases after delete %v", as)
	}

	e.cfg.LibraryRoot = t.TempDir()
	if loc = post("/folders/map", url.Values{"series": {"154587"}, "folder": {"Frieren (2023)"}}); !strings.Contains(loc, "msg=") {
		t.Errorf("map redirect %q", loc)
	}
	sr, _ := e.st.GetSeries(ctx, 154587)
	if sr.FolderPath == nil || *sr.FolderPath != "Frieren (2023)" || !sr.FolderLocked {
		t.Errorf("folder %v locked %v", sr.FolderPath, sr.FolderLocked)
	}
	// Once mapped, the folder is no longer offered as unmapped.
	if body := e.page("GET", "/folders", nil, 200).Body.String(); strings.Contains(body, "Use folder…") {
		t.Errorf("mapped folder still listed: %s", body)
	}
	if loc = post("/series/154587/folder", url.Values{"custom": {"../x"}, "action": {"map"}}); !strings.Contains(loc, "err=") {
		t.Errorf("path escape accepted: %q", loc)
	}
	post("/series/154587/folder", url.Values{"action": {"clear"}})
	if sr, _ = e.st.GetSeries(ctx, 154587); sr.FolderPath != nil {
		t.Errorf("folder not cleared: %v", *sr.FolderPath)
	}

	post("/series/154587/monitor", url.Values{"monitored": {"0"}})
	if sr, _ = e.st.GetSeries(ctx, 154587); sr.Monitored {
		t.Error("still monitored")
	}

	post("/releases/pin", url.Values{"series": {"130003"}, "infohash": {evilHash}})
	if pins, _ := e.st.ListPins(ctx); len(pins) != 1 || pins[0].SeriesID != 130003 {
		t.Errorf("pins %v", pins)
	}
	post("/series/130003/pins/delete", url.Values{"kind": {"infohash"}, "key": {evilHash}})
	if pins, _ := e.st.ListPins(ctx); len(pins) != 0 {
		t.Errorf("pins after delete %v", pins)
	}
	post("/series/130003/pins", url.Values{"kind": {"prefix"}, "key": {"[Grp] Bocchi"}})
	if pins, _ := e.st.ListPins(ctx); len(pins) != 1 {
		t.Errorf("prefix pin %v", pins)
	}
}

func TestUIPlanAndRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true,
		Plan: &planner.Plan{Budget: 20,
			Picks:      []planner.Pick{{SeriesID: 130003, SeriesTitle: "Bocchi the Rock!", Episodes: []int{3}, Reasons: []string{"best group"}}},
			Unresolved: []planner.Unresolved{{SeriesID: 154587, SeriesTitle: "Frieren", Episodes: []int{1}, Reason: "no release"}}}}
	rec := e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/plan?msg=") {
		t.Errorf("preview redirect %q", loc)
	}
	e.srv.Wait()
	body := e.page("GET", "/plan", nil, 200).Body.String()
	for _, w := range []string{"Would download", "Bocchi the Rock!", "best group", "Still missing", "no release"} {
		if !strings.Contains(body, w) {
			t.Errorf("preview misses %q", w)
		}
	}
	if o := e.run.runs(); len(o) != 1 || o[0].Kind != orchestrator.KindPlan || !o[0].Scan || o[0].Sync {
		t.Errorf("preview opts %+v", o)
	}

	rec = e.page("POST", "/plan/run", url.Values{}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/?msg=") {
		t.Errorf("run redirect %q", loc)
	}
	e.srv.Wait()
	if o := e.run.runs(); len(o) != 2 || o[1].Kind != orchestrator.KindRun {
		t.Errorf("run opts %+v", o)
	}

	e.run.busy = true
	e.page("POST", "/plan/run", url.Values{}, http.StatusConflict)
	e.page("POST", "/plan/preview", url.Values{}, http.StatusConflict)
}

// The panel polls while the preview runs; once it ended, the polling request replaces the page's
// state (#plan-state) with the buttons and the warning of the new state, under the URL /plan.
func TestPlanPanelFollowsEndOfPreview(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.release = make(chan struct{})
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true, Plan: &planner.Plan{Budget: 20}}
	e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
	panel := func(htmx bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/plan/panel", nil)
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("GET /plan/panel = %d", rec.Code)
		}
		return rec
	}
	rec := panel(true)
	if !strings.Contains(rec.Body.String(), `hx-get="/plan/panel"`) || rec.Header().Get("HX-Redirect") != "" || rec.Header().Get("HX-Refresh") != "" {
		t.Errorf("running panel: headers %v, body %s", rec.Header(), rec.Body.String())
	}
	close(e.run.release)
	e.srv.Wait()
	rec = panel(true)
	h := rec.Header()
	if h.Get("HX-Retarget") != "#plan-state" || h.Get("HX-Reswap") != "outerHTML" || h.Get("HX-Replace-Url") != "/plan" || h.Get("HX-Redirect") != "" {
		t.Errorf("finished panel headers %v", h)
	}
	b := rec.Body.String()
	if strings.Contains(b, "hx-trigger") || strings.Contains(b, " disabled") {
		t.Errorf("finished panel polls again or keeps the buttons disabled: %s", b)
	}
	for _, want := range []string{`<div id="plan-state">`, `id="preview"`, `<p id="flash" hx-swap-oob="delete">`} {
		if !strings.Contains(b, want) {
			t.Errorf("finished panel: missing %q in %s", want, b)
		}
	}
	if rec = panel(false); rec.Header().Get("HX-Retarget") != "" || !strings.Contains(rec.Body.String(), `id="preview"`) {
		t.Errorf("plain panel: headers %v", rec.Header())
	}
	body := e.page("GET", "/plan", nil, 200).Body.String()
	for _, w := range []string{"A run is in progress", "Preview started", "hx-trigger", " disabled"} {
		if strings.Contains(body, w) {
			t.Errorf("finished /plan contains %q", w)
		}
	}
}

// The preview says how it ended in a live region outside the panel it replaces; while it
// runs the panel is busy and says nothing.
func TestPlanPanelAnnouncesEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.release = make(chan struct{})
	e.run.result = &orchestrator.Result{RunID: 7, Kind: orchestrator.KindPlan, DryRun: true, Plan: &planner.Plan{Budget: 20,
		Picks: []planner.Pick{{SeriesID: 130003, SeriesTitle: "Bocchi the Rock!", Episodes: []int{3}}}}}
	e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)

	running := e.page("GET", "/plan/panel", nil, 200).Body.String()
	if !strings.Contains(running, `<section class="panel" id="preview" aria-busy="true"`) || strings.Contains(running, "hx-swap-oob") {
		t.Errorf("running panel: %s", running)
	}
	page := e.page("GET", "/plan", nil, 200).Body.String()
	say, panel := strings.Index(page, `<p id="preview-say" class="sr-only" role="status"></p>`), strings.Index(page, `<section class="panel" id="preview"`)
	if say < 0 || panel < 0 || say > panel || strings.Count(page, `id="preview-say"`) != 1 {
		t.Errorf("/plan: preview-say at %d, the panel at %d", say, panel)
	}

	close(e.run.release)
	e.srv.Wait()
	done := e.page("GET", "/plan/panel", nil, 200).Body.String()
	// innerHTML keeps the region that was in the page at load; "true" (outerHTML) would replace it.
	if want := `<p id="preview-say" class="sr-only" role="status" hx-swap-oob="innerHTML">The preview finished: 1 to download.</p>`; !strings.Contains(done, want) || strings.Contains(done, `hx-swap-oob="true"`) {
		t.Errorf("done panel: missing %q in %s", want, done)
	}
	if strings.Contains(done, "aria-busy") {
		t.Errorf("done panel is still busy: %s", done)
	}

	e.run.err = errors.New("boom")
	e.run.result = nil
	e.page("POST", "/plan/preview", url.Values{}, http.StatusSeeOther)
	e.srv.Wait()
	if failed := e.page("GET", "/plan/panel", nil, 200).Body.String(); !strings.Contains(failed, `role="status" hx-swap-oob="innerHTML">The preview could not run.</p>`) {
		t.Errorf("failed panel: %s", failed)
	}
}

func TestUILoginAndCSRF(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	html := header("Accept", "text/html")

	// Assets and the login page are public; everything else sends a browser to /login.
	a.want(a.do("GET", "/login", ""), 200)
	a.want(a.do("GET", "/static/app.css", ""), 200)
	for _, p := range []string{"/", "/series", "/series/1", "/plan", "/runs", "/doctor", "/ui/live"} {
		rec := a.do("GET", p, "", html)
		a.want(rec, 303)
		want := "/login?next=" + url.QueryEscape(p)
		if p == "/" {
			want = "/login"
		}
		if rec.Header().Get("Location") != want {
			t.Errorf("GET %s redirects to %q", p, rec.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/series/1/aliases", "/plan/run", "/folders/map", "/logout"} {
		a.want(a.do("POST", p, ""), 401)
	}

	form := func(target, body string, opts ...reqOpt) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), "POST", target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, o := range opts {
			o(req)
		}
		rec := httptest.NewRecorder()
		a.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	a.want(form("/login", "password=wrong"), 401)
	rec := form("/login", "password="+testPassword)
	a.want(rec, 303)
	var sess *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			sess = c
		}
	}
	if sess == nil || !sess.HttpOnly {
		t.Fatalf("no session cookie: %v", rec.Result().Cookies())
	}

	rec = a.do("GET", "/series", "", cookie(sess), html)
	a.want(rec, 200)
	m := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no csrf field in the page (logout form): %s", rec.Body.String())
	}
	csrf := m[1]

	// A form without the token is refused, with it the logout works.
	a.want(form("/logout", "", cookie(sess)), 403)
	a.want(form("/logout", "csrf_token=bogus", cookie(sess)), 403)
	a.want(form("/logout", "csrf_token="+csrf, cookie(sess)), 303)
	a.want(a.do("GET", "/series", "", cookie(sess), html), 303)
}

func TestUILoginNotNeededElsewhere(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, func(c *config.Config) { c.Auth.Mode = config.AuthNone })
	rec := a.do("GET", "/login", "")
	a.want(rec, 303) // nothing to log in to
	a.want(a.do("GET", "/", "", header("Accept", "text/html")), 200)
}

func TestFavicon(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)

	// GET /static/favicon.svg without login is 200 with the right content type.
	rec := a.do("GET", "/static/favicon.svg", "")
	a.want(rec, 200)
	if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("favicon content-type %q", ct)
	}

	// GET /favicon.ico without login is 301 to /static/favicon.svg.
	rec = a.do("GET", "/favicon.ico", "")
	a.want(rec, 301)
	if loc := rec.Header().Get("Location"); loc != "/static/favicon.svg" {
		t.Errorf("favicon.ico redirect %q", loc)
	}

	// The login page and a logged-in page contain the <link rel="icon">.
	rec = a.do("GET", "/login", "", header("Accept", "text/html"))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), `<link rel="icon"`) {
		t.Error("login page missing <link rel=\"icon\">")
	}

	c, _ := a.login()
	rec = a.do("GET", "/", "", cookie(c), header("Accept", "text/html"))
	a.want(rec, 200)
	if !strings.Contains(rec.Body.String(), `<link rel="icon"`) {
		t.Error("dashboard page missing <link rel=\"icon\">")
	}
}

func TestWideShell(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, p := range []string{"/series", "/calendar", "/season"} {
		body := e.page("GET", p, nil, 200).Body.String()
		if !strings.Contains(body, `<main id="main">`) || strings.Contains(body, `class="measure"`) {
			t.Errorf("%s: want a full-width <main id=\"main\">", p)
		}
	}
	for _, p := range []string{"/settings", "/settings/gates"} {
		if body := e.page("GET", p, nil, 200).Body.String(); !strings.Contains(body, `<main id="main" class="measure">`) {
			t.Errorf("%s: want <main id=\"main\" class=\"measure\">", p)
		}
	}
	if body := e.page("GET", "/setup?step=2", nil, 200).Body.String(); !strings.Contains(body, `<main id="main" class="measure">`) {
		t.Error("/setup: want <main id=\"main\" class=\"measure\">")
	}
	css := readUI(t, "static/app.css")
	for _, bad := range []string{"max-width: 72rem", "var(--border"} {
		if strings.Contains(css, bad) {
			t.Errorf("app.css still contains %q", bad)
		}
	}
	for _, want := range []string{"main.measure", "110rem", "@media (min-width: 64rem)", "@media (min-width: 90rem)", "@media (min-width: 120rem)"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// The wizard numbers its steps in an <ol class="plain">; the stylesheet must reset
// ol.plain like ul.plain, or the browser numbers each step twice ("1. 1. Admin...").
func TestStylesheetResetsOrderedLists(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	if !strings.Contains(css, "ol.plain") {
		t.Errorf("app.css does not reset ol.plain:\n%s", css)
	}
}

// Only the component classes of docs/UI.md are used: every page newEnv can reach is rendered, none of
// the names below is a class on it, and every badge is neutral or carries exactly one of the six tones.
func TestComponentClasses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	e.srv.o.Dev = true // routes /styleguide
	// Name -> the component to use instead. Badge state names are checked on the badges below:
	// some of them (skipped, wanted) are the class of an episode cell.
	removed := map[string]string{
		"flash": "alert", "note": "alert warn", "dry": "alert warn / badge warn", "sr": "sr-only",
		"form-grid": "fields", "filters": "inline-form", "finished-row": "inline-form",
		"filters-links": "subnav", "tabs": "subnav", "grid": "tape", "state": "badge with its tone",
	}
	tones := []string{toneOK, toneWarn, toneBad, toneInfo, toneInFlight, toneWanted}
	classAttr := regexp.MustCompile(`class="([^"]*)"`)
	badges := 0
	for _, p := range []string{
		"/", "/ui/live", "/ui/health", "/calendar", "/season", "/series", "/series?status=all&view=table", "/series?q=frieren&find=1",
		"/series/130003", "/series/130003?tab=settings", "/series/130003?tab=details", "/series/154587", "/series/154587?tab=settings",
		"/series/130003/fix", "/folders", "/folders?path=Frieren+%282023%29", "/releases/pin?infohash=" + evilHash,
		"/approvals", "/runs", "/runs/1", "/plan", "/doctor",
		"/diagnostics", "/diagnostics/activity", "/diagnostics/unidentified", "/diagnostics/conflicts",
		"/settings", "/settings/downloads", "/settings/gates", "/settings/quality", "/settings/system",
		"/rules", "/rules/new", "/groups", "/groups?series=130003",
		"/setup?step=1", "/setup?step=2", "/setup?step=3", "/setup?step=4", "/setup?step=5", "/setup?step=6", "/styleguide",
	} {
		body := e.page("GET", p, nil, 200).Body.String()
		for _, m := range classAttr.FindAllStringSubmatch(body, -1) {
			classes := strings.Fields(m[1])
			for _, c := range classes {
				if repl, gone := removed[c]; gone {
					t.Errorf("GET %s: class %q in %s; use %q", p, c, m[0], repl)
				}
			}
			if !slices.Contains(classes, "badge") {
				continue
			}
			badges++
			rest := slices.DeleteFunc(slices.Clone(classes), func(c string) bool { return c == "badge" })
			if len(rest) > 1 || (len(rest) == 1 && !slices.Contains(tones, rest[0])) {
				t.Errorf("GET %s: %s is not neutral and not one of the tones %v", p, m[0], tones)
			}
		}
	}
	if badges < 40 {
		t.Errorf("only %d badges on all pages: the test does not see them", badges)
	}
}

// The stylesheet keeps its conventions: no shadow (elevation is the border), no --panel alias, one
// literal control height, one rule that draws the panel box, and no selector for a class that is
// not a component.
func TestStylesheetConventions(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	for _, gone := range []string{"box-shadow", "--shadow", "--panel:", "var(--panel)", ".flash", ".banner.dry", ".sr,", ".sr ", ".form-grid", ".filters",
		".finished-row", ".tabs", ".grid", ".badge.pass", ".badge.picked", ".badge.completed", ".badge.fail", ".badge.rejected", ".badge.running",
		".badge.downloading", ".badge.queued", ".badge.stalled", ".badge.dry", ".badge.skip", "main section[id]", ".cols > section"} {
		if strings.Contains(css, gone) {
			t.Errorf("app.css contains %q", gone)
		}
	}
	// The control height is one literal; phones point it at the touch height, and no rule holds a
	// height of its own for a button, an input or a select.
	if n := len(regexp.MustCompile(`--ctl-h:\s*[\d.]+rem`).FindAllString(css, -1)); n != 1 {
		t.Errorf("--ctl-h has %d literal definitions, want 1", n)
	}
	if n := strings.Count(css, "--ctl-h:"); n != 2 || !strings.Contains(css, "--ctl-h: var(--ctl-h-touch);") {
		t.Errorf("--ctl-h is set %d times, want the token and the phone override to --ctl-h-touch", n)
	}
	_, rules, _ := strings.Cut(css, "==== Base")
	if m := regexp.MustCompile(`(?m)^.*\bmin-height:\s*[\d.]+rem.*$`).FindAllString(rules, -1); len(m) != 0 {
		t.Errorf("rules with a literal min-height, want none (the month's cell takes a spacing token): %q", m)
	}
	// One rule draws the panel box: the only one that reads --panel-bg or --panel-line.
	for _, tok := range []string{"var(--panel-bg)", "var(--panel-line)", "var(--panel-radius)"} {
		if n := strings.Count(rules, tok); n != 1 {
			t.Errorf("%s is read %d times, want once (the panel rule)", tok, n)
		}
	}
	if !regexp.MustCompile(`(?m)^\.panel, fieldset, \.choice, \.ranked li \{ background: var\(--panel-bg\); border: var\(--bw\) solid var\(--panel-line\); border-radius: var\(--panel-radius\); \}$`).MatchString(css) {
		t.Error("app.css lacks the one panel rule")
	}
	// Six badge tones, each one rule.
	if n := len(regexp.MustCompile(`(?m)^\.badge\.[a-z]+ \{`).FindAllString(css, -1)); n != 6 {
		t.Errorf("%d badge tone rules, want 6", n)
	}
}

// spriteIDs are the ids of the symbols of static/icons.svg.
func spriteIDs(t *testing.T) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol id="([^"]+)"`).FindAllStringSubmatch(readUI(t, "static/icons.svg"), -1) {
		ids[m[1]] = true
	}
	if len(ids) == 0 {
		t.Fatal("static/icons.svg has no symbols")
	}
	return ids
}

// The unicode marks and the emoji the sprite replaced stay out of the templates and the Go
// code of internal/web, and every icon a template or an episode state names is in the sprite.
func TestIconsReplaceGlyphs(t *testing.T) {
	t.Parallel()
	gone := []string{"←", "→", "↑", "↓", "⋮", "☰", "&#9776;", "✓", "✗", "⊘", "🔒"}
	check := func(path string) {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range gone {
			if strings.Contains(string(src), g) {
				t.Errorf("%s contains %q; use {{icon \"name\"}} with a word beside it", path, g)
			}
		}
	}
	templates, err := filepath.Glob("ui/templates/*.html")
	if err != nil || len(templates) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	ids := spriteIDs(t)
	iconCall := regexp.MustCompile(`\{\{icon "([^"]*)"\}\}|#(i-[a-z-]+)"`)
	for _, p := range templates {
		check(p)
		src, _ := os.ReadFile(p)
		for _, m := range iconCall.FindAllStringSubmatch(string(src), -1) {
			if id := "i-" + m[1]; m[1] != "" && !ids[id] {
				t.Errorf("%s uses the icon %q, which the sprite lacks", p, m[1])
			}
			if m[2] != "" && !ids[m[2]] {
				t.Errorf("%s references %q, which the sprite lacks", p, m[2])
			}
		}
	}
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			check(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{epPresent, epInFlight, epWanted, epRemoved, epBlocked, epSkipped, epUnavailable, "unknown"} {
		if !ids["i-"+stateIcon(st)] {
			t.Errorf("stateIcon(%q) = %q, which the sprite lacks", st, stateIcon(st))
		}
	}
	for _, tone := range []string{toneOK, toneWarn, toneBad, toneInfo, toneInFlight, toneWanted} {
		if !ids["i-"+toneIcon(tone)] {
			t.Errorf("toneIcon(%q) = %q, which the sprite lacks", tone, toneIcon(tone))
		}
	}
}

// The pages use the system fonts: no @font-face, nothing fetched by the stylesheet, and the
// CSP allows no font (default-src 'none' covers it).
func TestNoWebFonts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	css := e.page("GET", "/static/app.css", nil, 200).Body.String()
	for _, bad := range []string{"@font-face", "url("} {
		if strings.Contains(css, bad) {
			t.Errorf("app.css contains %q", bad)
		}
	}
	csp := e.page("GET", "/", nil, 200).Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "font-src") {
		t.Errorf("CSP %q: want default-src 'none' and no font-src", csp)
	}
}

// TestHTMXOnlyWhereUsed: a page loads htmx only when it has hx- attributes, and every
// page of the route table that has them loads it.
func TestHTMXOnlyWhereUsed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seedUI(t, e)
	const script = "/static/htmx.min.js"
	for path, want := range map[string]bool{"/": true, overviewPath: true, "/series": false, "/calendar": false} {
		if got := strings.Contains(e.page("GET", path, nil, 200).Body.String(), script); got != want {
			t.Errorf("%s loads htmx = %v, want %v", path, got, want)
		}
	}
	hx := regexp.MustCompile(`\shx-[a-z-]+=`)
	params := strings.NewReplacer("{id}", "130003", "{step}", "1", "{$}", "")
	n := 0
	for _, p := range e.srv.uiPatterns {
		method, path, _ := strings.Cut(p, " ")
		if method != "GET" {
			continue
		}
		rec := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", params.Replace(path), nil))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
			continue
		}
		n++
		if hx.MatchString(body) && !strings.Contains(body, script) {
			t.Errorf("%s has hx- attributes but does not load htmx", p)
		}
	}
	if n < 20 {
		t.Errorf("only %d pages checked", n)
	}
}

// The copy of /folders: it leads with the task, the rescan panel comes last, and the fix
// and folder-mapping acts use their names ("Fix the match").
func TestFoldersLeadsWithTask(t *testing.T) {
	e := newEnv(t)
	seedUI(t, e)
	for _, path := range []string{"/folders", "/", "/series/154587", "/series/154587/fix"} {
		m := mainOf(t, e.page("GET", path, nil, 200).Body.String())
		for _, old := range []string{"wrong show", "Map folder", "Map…"} {
			if strings.Contains(m, old) {
				t.Errorf("%s still says %q", path, old)
			}
		}
	}
	if m := mainOf(t, e.page("GET", "/series/154587", nil, 200).Body.String()); !strings.Contains(m, "Fix the match") {
		t.Error("series page does not link Fix the match")
	}
	if m := mainOf(t, e.page("GET", "/series/154587/fix", nil, 200).Body.String()); !strings.Contains(m, "<h1>Fix the match</h1>") {
		t.Error("fix page h1")
	}
	m := mainOf(t, e.page("GET", "/folders", nil, 200).Body.String())
	lead := strings.Index(m, "These folders match no series. Use each one for a series, or ignore it.")
	table := strings.Index(m, "<table")
	scan := strings.Index(m, "<h2>Scan the library</h2>")
	if lead < 0 || table < lead || scan < table || !strings.Contains(m, "Use folder…") {
		t.Errorf("order lead %d table %d scan %d", lead, table, scan)
	}
	if !strings.Contains(mainOf(t, e.page("GET", "/", nil, 200).Body.String()), "Use folder…") {
		t.Error("dashboard does not link Use folder…")
	}
}
