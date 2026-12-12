// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// folderDirs makes a library with one series folder and a download folder next to it.
func folderDirs(t *testing.T) (library, downloads string) {
	t.Helper()
	root := t.TempDir()
	library, downloads = filepath.Join(root, "anime"), filepath.Join(root, "downloads")
	for _, d := range []string{filepath.Join(library, "Bocchi the Rock!"), downloads} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(library, "Bocchi the Rock!", "01.mkv"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return library, downloads
}

func TestFoldersCardSave(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	library, downloads := folderDirs(t)
	loc := e.post("/settings/folders", url.Values{"library_root": {" " + library + " "}, "download_dir": {downloads}})
	if !strings.HasPrefix(loc, "/settings/library?") || !strings.Contains(loc, "preview=1") || !strings.HasSuffix(loc, "#folders") || strings.Contains(loc, "err=") {
		t.Fatalf("redirect %q", loc)
	}
	if eff := e.srv.effective(ctx); eff.LibraryRoot != library || eff.DownloadDir != downloads {
		t.Errorf("stored library %q, downloads %q", eff.LibraryRoot, eff.DownloadDir)
	}
	page, _, _ := strings.Cut(loc, "#") // a browser does not send the fragment
	body := html.UnescapeString(e.page("GET", page, nil, http.StatusOK).Body.String())
	for _, w := range []string{"What is there", "1 folders and 1 video files", "Bocchi the Rock!", `value="` + downloads + `"`} {
		if !strings.Contains(body, w) {
			t.Errorf("page after the save lacks %q", w)
		}
	}
	// Without the save, the page does not walk the library.
	if body := e.page("GET", libraryPath, nil, http.StatusOK).Body.String(); strings.Contains(body, "What is there") {
		t.Error("the preview is shown without a save")
	}
	// An empty download folder clears it.
	e.post("/settings/folders", url.Values{"library_root": {library}, "download_dir": {""}})
	if eff := e.srv.effective(ctx); eff.DownloadDir != "" {
		t.Errorf("download folder %q after clearing", eff.DownloadDir)
	}
}

// The archive folder: an existing folder is stored, a missing one is refused with
// nothing stored, an empty one clears it.
func TestFoldersCardArchive(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	library, downloads := folderDirs(t)
	archive := filepath.Join(filepath.Dir(library), "archive")
	if err := os.Mkdir(archive, 0o750); err != nil {
		t.Fatal(err)
	}
	form := func(a string) url.Values {
		return url.Values{"library_root": {library}, "download_dir": {downloads}, "archive_root": {a}}
	}
	missing := filepath.Join(archive, "nope")
	body := html.UnescapeString(e.page("POST", "/settings/folders", form(missing), http.StatusBadRequest).Body.String())
	for _, w := range []string{"Not saved: Archive folder", "does not exist", `value="` + missing + `"`} {
		if !strings.Contains(body, w) {
			t.Errorf("answer lacks %q", w)
		}
	}
	if stored, err := settings.Stored(ctx, e.st, "library_root", "download_dir", "archive_root"); err != nil || len(stored) != 0 {
		t.Errorf("stored %v (%v) after a rejected save", stored, err)
	}

	if loc := e.post("/settings/folders", form(archive)); strings.Contains(loc, "err=") {
		t.Fatalf("redirect %q", loc)
	}
	if got := e.srv.effective(ctx).ArchiveRoot; got != archive {
		t.Errorf("archive folder %q, want %q", got, archive)
	}
	page := html.UnescapeString(e.page("GET", libraryPath, nil, http.StatusOK).Body.String())
	if !strings.Contains(page, `value="`+archive+`"`) {
		t.Error("the card does not show the stored archive folder")
	}

	e.post("/settings/folders", form(""))
	if got := e.srv.effective(ctx).ArchiveRoot; got != "" {
		t.Errorf("archive folder %q after clearing", got)
	}
}

func TestFoldersCardRejects(t *testing.T) {
	t.Parallel()
	library, downloads := folderDirs(t)
	readOnly := filepath.Join(filepath.Dir(library), "readonly")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) }) //nolint:gosec // G302: a test folder, made removable again
	inside := filepath.Join(library, "incoming")
	if err := os.Mkdir(inside, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, library, downloads, want string
	}{
		{"library missing", filepath.Join(library, "nope"), downloads, "does not exist"},
		{"downloads missing", library, filepath.Join(downloads, "nope"), "does not exist"},
		{"library not writable", readOnly, downloads, "is not writable"},
		{"downloads not writable", library, readOnly, "is not writable"},
		{"library relative", "anime", downloads, "library_root: must be an absolute path"},
		{"downloads relative", library, "downloads", "download_dir: must be an absolute path"},
		{"downloads inside library", library, inside, "must be outside library_root"},
		{"downloads contain library", library, filepath.Dir(library), "must not contain library_root"},
		{"library empty", "", downloads, "Enter the folder"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "library not writable" || c.name == "downloads not writable" {
				if os.Geteuid() == 0 {
					t.Skip("root writes to any folder")
				}
			}
			e := newEnv(t)
			body := html.UnescapeString(e.page("POST", "/settings/folders",
				url.Values{"library_root": {c.library}, "download_dir": {c.downloads}}, http.StatusBadRequest).Body.String())
			if !strings.Contains(body, "Not saved: ") || !strings.Contains(body, c.want) {
				t.Errorf("answer lacks %q", c.want)
			}
			if !strings.Contains(body, `value="`+c.downloads+`"`) {
				t.Error("the form does not keep what was typed")
			}
			if !strings.Contains(body, "<h1>Library</h1>") {
				t.Error("a refused save does not show the Library page")
			}
			stored, err := settings.Stored(context.Background(), e.st, "library_root", "download_dir")
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) != 0 {
				t.Errorf("stored %v after a rejected save", stored)
			}
		})
	}
}

// mapPagePath stores an unmapped folder whose best guess is Frieren and returns its map page.
func mapPagePath(t *testing.T, e *env) string {
	t.Helper()
	guess := int64(154587)
	if err := e.st.UpsertLibraryFolder(context.Background(), store.LibraryFolder{Path: "Sousou", Method: store.FolderNone,
		Suggestion: &guess, Confidence: 0.65, Notes: "best guess Frieren [154587] at 0.65", ScannedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	return "/folders?path=Sousou"
}

// currentNav is the href of the rail link marked as the current page.
func currentNav(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<a href="([^"]*)" aria-current="page">`).FindAllStringSubmatch(body, -1)
	if len(m) != 1 {
		t.Fatalf("%d rail links marked current", len(m))
	}
	return m[0][1]
}

func TestFolderPagesMarkSeriesRail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := mapPagePath(t, e)
	list := currentNav(t, e.page("GET", "/folders", nil, http.StatusOK).Body.String())
	pick := currentNav(t, e.page("GET", p, nil, http.StatusOK).Body.String())
	pin := currentNav(t, e.page("GET", "/releases/pin?infohash=abc", nil, http.StatusOK).Body.String())
	if list != pick || list != pin || list == "/" {
		t.Errorf("rail marks %q on /folders, %q on the map page, %q on the pin page", list, pick, pin)
	}
}

func TestMapFolderPage(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist") // newEnv with a list sync, so the page offers the search
	body := e.page("GET", mapPagePath(t, e), nil, http.StatusOK).Body.String()
	main := mainOf(t, body)
	if !strings.HasPrefix(main, `<main id="main" class="measure">`) {
		t.Errorf("main is not a measure page: %.40s", main)
	}
	if !strings.Contains(main, `<p class="crumb"><a href="/folders">`) {
		t.Error("no crumb back to /folders")
	}
	if !strings.Contains(main, `Best guess: <a href="/series/154587">Sousou no Frieren</a> (65%)`) {
		t.Error("the note does not name the best guess with a percentage")
	}
	if regexp.MustCompile(`\[\d+\]`).MatchString(main) || strings.Contains(main, " at 0.") {
		t.Error("the page shows an internal id or a raw score")
	}
	in := regexp.MustCompile(`<input type="text" id="([^"]+)" name="q"`).FindStringSubmatch(main)
	if in == nil || !strings.Contains(main, `<label for="`+in[1]+`">Title</label>`) {
		t.Error("the search input has no visible label")
	}
	assertButtonsInActions(t, main)
}

func TestPinReleasePageCrumb(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for target, want := range map[string]string{
		"/releases/pin?infohash=abc":                   `<a href="/runs">`,
		"/releases/pin?infohash=abc&run=7":             `<a href="/runs/7">`,
		"/releases/pin?infohash=abc&from=unidentified": `<a href="/diagnostics/unidentified">`,
	} {
		main := mainOf(t, e.page("GET", target, nil, http.StatusOK).Body.String())
		if !strings.Contains(main, `<p class="crumb">`+want) {
			t.Errorf("%s: crumb is not %s", target, want)
		}
		if !strings.Contains(main, `class="measure"`) {
			t.Errorf("%s: main is not a measure page", target)
		}
		assertButtonsInActions(t, main)
	}
}

// assertButtonsInActions checks that every submit button of a block form sits in a div.actions.
func assertButtonsInActions(t *testing.T, main string) {
	t.Helper()
	for _, f := range regexp.MustCompile(`(?s)<form [^>]*class="stack"[^>]*>.*?</form>`).FindAllString(main, -1) {
		if n := strings.Count(f, `type="submit"`); n == 0 || n != len(regexp.MustCompile(`<div class="actions"><button[^>]*type="submit"`).FindAllString(f, -1)) {
			t.Errorf("a submit button is outside .actions: %s", f)
		}
	}
}

// POST /folders/scan starts a scan-only run; full=1 is the one of `scan --full`.
func TestScanLibraryForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := e.page("POST", "/folders/scan", url.Values{}, http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/folders?msg=Scan+started") {
		t.Errorf("redirect %q", loc)
	}
	e.srv.Wait()
	if o := e.run.runs(); len(o) != 1 || o[0].Kind != orchestrator.KindScan || o[0].FullScan {
		t.Errorf("opts %+v", o)
	}
	rows, err := e.st.ListAudit(context.Background(), store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Action != "library.scan" || rows[0].Result != "ok" {
		t.Errorf("audit %+v", rows)
	}

	e.page("POST", "/folders/scan", url.Values{"full": {"1"}}, http.StatusSeeOther)
	e.srv.Wait()
	if o := e.run.runs(); len(o) != 2 || o[1].Kind != orchestrator.KindScan || !o[1].FullScan {
		t.Errorf("full opts %+v", o)
	}
}

// While a run is in progress the form starts nothing, says why on the page and is disabled.
func TestScanLibraryFormWhileBusy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.run.busy = true
	rec := e.page("POST", "/folders/scan", url.Values{}, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/folders?") {
		t.Fatalf("redirect %q", loc)
	}
	e.srv.Wait()
	if o := e.run.runs(); len(o) != 0 {
		t.Errorf("started %+v", o)
	}
	body := html.UnescapeString(e.page("GET", loc, nil, http.StatusOK).Body.String())
	if !strings.Contains(body, "another run is in progress") {
		t.Errorf("no error on the page: %s", mainOf(t, body))
	}
	if !regexp.MustCompile(`<button type="submit" disabled>Scan the library</button> <span class="muted">A run is in progress.</span>`).MatchString(body) {
		t.Errorf("button not disabled: %s", mainOf(t, body))
	}
}

// With no scan on record the empty state offers the button, not a preview on /plan.
func TestFoldersEmptyStateOffersScan(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	main := mainOf(t, e.page("GET", "/folders", nil, http.StatusOK).Body.String())
	if !strings.Contains(main, "No scan has run, so no folders are known.") ||
		!strings.Contains(main, `action="/folders/scan"`) || !strings.Contains(main, ">Scan the library</button>") {
		t.Errorf("no scan button: %s", main)
	}
	if strings.Contains(main, `href="/plan"`) {
		t.Errorf("links to /plan: %s", main)
	}
}

// The form needs the CSRF token of a session and, for a token, the scope of POST /plan/run.
func TestScanLibraryFormIsGuarded(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, csrf := a.login()
	form := header("Content-Type", "application/x-www-form-urlencoded")
	a.want(a.do("POST", "/folders/scan", "", cookie(c), form), http.StatusForbidden)
	a.want(a.do("POST", "/folders/scan", "csrf_token=wrong", cookie(c), form), http.StatusForbidden)
	a.want(a.do("POST", "/folders/scan", "csrf_token="+csrf, cookie(c), form), http.StatusSeeOther)
	tokens := scopeTokens(t, a)
	for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
		a.want(a.do("POST", "/plan/run", "", tokens[sc], form), http.StatusForbidden)
		a.want(a.do("POST", "/folders/scan", "", tokens[sc], form), http.StatusForbidden)
	}
	a.want(a.do("POST", "/folders/scan", "", tokens[store.ScopeAdmin], form), http.StatusSeeOther)
}

// Settings, Library: the folders, the folder names and free space, organising and the
// media server on one page; Overview and System do not hold them.
func TestLibraryPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := mainOf(t, e.page("GET", libraryPath, nil, http.StatusOK).Body.String())
	for _, w := range []string{"<h1>Library</h1>", `<a href="/settings/library" aria-current="page">Library</a>`,
		`name="library_root"`, `name="download_dir"`, `name="archive_root"`,
		`id="naming"`, `name="folder_template" value="{title_romaji}"`, `name="min_free_space"`,
		`action="/settings/organise"`, `name="layout"`, "Jellyfin layout:",
		`id="media-server"`, "<h2>Media server</h2>", `href="/folders"`} {
		if !strings.Contains(body, w) {
			t.Errorf("Library lacks %q", w)
		}
	}
	if overview := mainOf(t, e.page("GET", overviewPath, nil, http.StatusOK).Body.String()); strings.Contains(overview, `id="folders"`) || strings.Contains(overview, `id="media-server"`) {
		t.Error("Overview still has the folders or the media server")
	}
	if system := mainOf(t, e.page("GET", systemPath, nil, http.StatusOK).Body.String()); strings.Contains(system, `id="organise"`) {
		t.Error("System still has the organise panel")
	}
}

func TestLibraryNamingForm(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	loc := e.post(libraryPath, url.Values{"folder_template": {"{title} ({year})"}, "min_free_space": {"50GiB"}})
	if !strings.HasPrefix(loc, libraryPath+"?") || !strings.HasSuffix(loc, "#naming") || strings.Contains(loc, "err=") {
		t.Errorf("redirect %q", loc)
	}
	eff := e.srv.effective(ctx)
	if eff.FolderTemplate != "{title} ({year})" || eff.MinFreeSpace != 50<<30 {
		t.Errorf("stored %q %d", eff.FolderTemplate, eff.MinFreeSpace)
	}
	if body := e.page("GET", libraryPath, nil, http.StatusOK).Body.String(); !strings.Contains(body, `value="50GiB"`) {
		t.Error("the stored size is not shown as 50GiB")
	}

	e = newEnv(t)
	for _, c := range []struct {
		tmpl, size, field string
	}{
		{"{name}", "50GiB", "folder_template"},
		{"", "50GiB", "folder_template"},
		{"{title}", "lots", "min_free_space"},
	} {
		b := html.UnescapeString(e.page("POST", libraryPath,
			url.Values{"folder_template": {c.tmpl}, "min_free_space": {c.size}}, http.StatusOK).Body.String())
		wantFieldError(t, b, c.field)
		if !strings.Contains(b, `name="folder_template" value="`+c.tmpl+`"`) || !strings.Contains(b, `value="`+c.size+`"`) {
			t.Errorf("%q %q: the typed values are not kept", c.tmpl, c.size)
		}
		if c.tmpl == "{name}" && !strings.Contains(b, "unknown placeholder {name}") {
			t.Errorf("the error does not name {name}")
		}
		if stored, err := settings.Stored(ctx, e.st, "folder_template", "min_free_space"); err != nil || len(stored) != 0 {
			t.Errorf("%q %q: stored %v (%v)", c.tmpl, c.size, stored, err)
		}
	}
}

func TestLibraryNamingNeedsCSRFAndAdmin(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	form := url.Values{"folder_template": {"{title}"}, "min_free_space": {"10GiB"}}
	c, _ := a.login()
	a.want(a.uiPost(libraryPath, form, cookie(c)), http.StatusForbidden)
	tokens := scopeTokens(t, a)
	for _, sc := range []store.Scope{store.ScopeRead, store.ScopeAct} {
		a.want(a.uiPost(libraryPath, form, tokens[sc]), http.StatusForbidden)
	}
	if got := a.srv.effective(t.Context()).FolderTemplate; got != "{title_romaji}" {
		t.Fatalf("a refused request stored %q", got)
	}
	before := len(auditRows(t, a))
	a.want(a.uiPost(libraryPath, form, uiSession(a)), http.StatusSeeOther)
	rows := auditRows(t, a)
	if len(rows) != before+1 || rows[0].Action != "settings.library" || !strings.Contains(string(rows[0].Args), `"min_free_space":"10GiB"`) {
		t.Errorf("audit rows %+v", rows)
	}
	if got := a.srv.effective(t.Context()).FolderTemplate; got != "{title}" {
		t.Errorf("stored %q", got)
	}
}
