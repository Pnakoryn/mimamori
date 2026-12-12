// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/settings"
)

// commandRe is a command of the binary named in a page; the page names the page instead.
var commandRe = regexp.MustCompile(`mimamori (auth|sync|scan|doctor|config|settings|user|secrets|token|backup|restore|notify|run|plan)\b`)

// commandAllowed are the mentions another open issue removes, each with its issue.
var commandAllowed = []string{}

// pagedResults are the doctor results of rows 4 to 11 of the paged settings tabs as the doctor builds them.
var pagedResults = []doctor.Result{
	{Name: "anilist token", Status: doctor.Fail, Detail: "anilist: token rejected", Hint: "AniList refused the token. Connect again in the AniList form.",
		Link: "/settings#c-anilist", CLIHint: "AniList refused the token. Run `mimamori auth anilist`, or connect again in the AniList form."},
	{Name: "library scan", Status: doctor.Warn, Detail: "no scanned files yet",
		Hint: `preview a run with "Sync the AniList list first" ticked: it syncs the list and scans the library`, Link: "/plan",
		CLIHint: "run `mimamori sync anilist` and then `mimamori scan`"},
	{Name: "library rescan", Status: doctor.Warn, Detail: "the stored scan was never recorded",
		Hint: "rescan needed: preview a run (the next scheduled run does it too)", Link: "/plan",
		CLIHint: "rescan needed: run `mimamori scan` (the next run or plan does it too)"},
	{Name: "library unknown", Status: doctor.Warn, Detail: "5 files scanned, only 0 identified",
		Hint: `preview a run with "Sync the AniList list first" ticked so folders can be matched, then map what stays unknown under Diagnostics, Unidentified files`,
		Link: "/plan", CLIHint: "run `mimamori sync anilist` first"},
	{Name: "config file", Status: doctor.Warn, Detail: "config.toml sets mode",
		Hint: "change these settings under Settings and remove them from the file", Link: "/settings",
		CLIHint: "change these settings under Settings or with `mimamori settings set`, and remove them from the file"},
	{Name: "mcp", Status: doctor.Warn, Detail: "enabled in the config, but answers 404",
		Hint: "restart the service in the Server panel so the agent endpoint is turned on", Link: "/settings/system#server",
		CLIHint: "restart the service so it reads the MCP setting"},
	{Name: "notifications", Status: doctor.Fail, Detail: "no notification channel is configured",
		Hint: "Enter the URL of a channel in the notifications form.", Link: "/settings"},
}

func noCommand(t *testing.T, where, body string) {
	t.Helper()
	for _, a := range commandAllowed {
		body = strings.ReplaceAll(body, a, "")
	}
	if m := commandRe.FindString(body); m != "" {
		t.Errorf("%s names the command %q", where, m)
	}
}

// A page, a doctor hint and the API name a page, never a command, where a page does the job.
func TestNoCommandInPages(t *testing.T) {
	t.Parallel()
	e, _ := anilistEnv(t)
	ctx := context.Background()

	// A config file that still sets an imported setting.
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("mode = \"approve\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	old := *e.cfg
	*e.cfg = *loaded
	e.cfg.Auth, e.cfg.LibraryRoot, e.cfg.Mode = old.Auth, old.LibraryRoot, old.Mode
	e.cfg.DataDir, e.cfg.Listen = t.TempDir(), "127.0.0.1:8085"
	if _, _, err := settings.Import(ctx, e.st, e.cfg, testNow); err != nil {
		t.Fatal(err)
	}

	e.srv.o.Doctor = func(context.Context) *doctor.Report { return &doctor.Report{Results: pagedResults} }
	e.srv.health = nil
	dash := e.page("GET", "/", nil, http.StatusOK).Body.String()
	noCommand(t, "/", dash)
	for _, w := range []string{`(<a href="/doctor">the doctor</a> lists what the file still sets)`} {
		if !strings.Contains(dash, w) {
			t.Errorf("dashboard lacks %q:\n%s", w, mainOf(t, dash))
		}
	}

	doc := e.page("GET", "/doctor", nil, http.StatusOK).Body.String()
	noCommand(t, "/doctor", doc)
	for _, w := range []string{
		`Connect again in the AniList form. <a href="/settings#c-anilist">Open Settings</a>`,
		`scans the library <a href="/plan">Open Plan</a>`,
		`does it too) <a href="/plan">Open Plan</a>`,
		`Unidentified files <a href="/plan">Open Plan</a>`,
		`remove them from the file <a href="/settings">Open Settings</a>`,
		`turned on <a href="/settings/system#server">Open System</a>`,
	} {
		if !strings.Contains(doc, w) {
			t.Errorf("/doctor lacks %q:\n%s", w, mainOf(t, doc))
		}
	}
	noCommand(t, "GET /api/doctor", e.do("GET", "/api/doctor", nil, http.StatusOK, nil).Body.String())

	// A token AniList refuses, on Connections and in the wizard.
	body := e.page("POST", "/settings/anilist", url.Values{"anilist_token": {"nope"}}, http.StatusOK).Body.String()
	if !strings.Contains(body, "Invalid token") {
		t.Errorf("the refusal is not shown:\n%s", mainOf(t, body))
	}
	noCommand(t, "refused token on Connections", body)
	body = e.page("POST", "/settings/anilist", url.Values{"anilist_token": {"nope"}, "return": {"/setup?step=2"}}, http.StatusOK).Body.String()
	noCommand(t, "refused token in the wizard", body)
	noCommand(t, "/settings", e.page("GET", "/settings", nil, http.StatusOK).Body.String())
	noCommand(t, "AniList test", e.page("POST", "/settings/connections/test/anilist", url.Values{}, http.StatusOK).Body.String())
	noCommand(t, "/setup?step=2", e.page("GET", "/setup?step=2", nil, http.StatusOK).Body.String())

	// Lists with a Kitsu and a second AniList account configured.
	e.cfg.Lists = []map[string]any{{"type": "kitsu"}, {"type": "anilist", "name": "work"}}
	lists := e.page("GET", listsPath, nil, http.StatusOK).Body.String()
	for _, id := range []string{`id="c-lists-kitsu"`, `id="c-lists-work"`} {
		if !strings.Contains(lists, id) {
			t.Errorf("/settings/lists lacks the card %s", id)
		}
	}
	noCommand(t, listsPath, lists)

	// Library with a Jellyfin entry that is not named jellyfin.
	e.cfg.MediaServers = []map[string]any{{"type": "jellyfin", "name": "living_room", "url": "http://lr:8096"}}
	library := e.page("GET", libraryPath, nil, http.StatusOK).Body.String()
	for _, w := range []string{`id="c-media-servers-living-room"`, `name="name" value="living_room"`} {
		if !strings.Contains(library, w) {
			t.Errorf("/settings/library lacks %s:\n%s", w, mainOf(t, library))
		}
	}
	noCommand(t, libraryPath, library)
}

// The login pages, every wizard step, every Settings page and /folders name no command either.
func TestNoCommandInOtherPages(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	for _, p := range []string{"/login", "/login/reset"} {
		noCommand(t, p, a.want(a.do("GET", p, ""), http.StatusOK).Body.String())
	}

	e, _ := anilistEnv(t)
	for _, s := range setupSteps {
		p := fmt.Sprintf("/setup?step=%d", s.N)
		noCommand(t, p, e.page("GET", p, nil, http.StatusOK).Body.String())
	}
	for _, tab := range settingsTabs {
		noCommand(t, tab.Path, e.page("GET", tab.Path, nil, http.StatusOK).Body.String())
	}
	// /folders renders its own page (no redirect).
	noCommand(t, "/folders", e.page("GET", "/folders", nil, http.StatusOK).Body.String())
}
