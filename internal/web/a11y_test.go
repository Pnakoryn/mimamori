// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

func readUI(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("ui/" + path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAdvancedTablesStack(t *testing.T) {
	t.Parallel()
	src := readUI(t, "templates/system.html")
	for _, m := range regexp.MustCompile(`<table[^>]*>`).FindAllString(src, -1) {
		if !strings.Contains(m, "stack-sm") {
			t.Errorf("%s lacks stack-sm", m)
		}
	}
}

func TestSignInInputsHaveLabels(t *testing.T) {
	t.Parallel()
	src := readUI(t, "templates/_connections.html")
	for _, name := range []string{"username", "password"} {
		re := regexp.MustCompile(`<input id="([^"]+)"[^>]*name="` + name + `"`)
		m := re.FindStringSubmatch(src)
		if m == nil || !strings.Contains(src, `<label class="sr-only" for="`+m[1]+`">`) {
			t.Errorf("sign-in input %q has no label", name)
		}
	}
}

// Every visible input and select of the map-folder page has a label: it is wrapped in one,
// a <label for> names its id, or it carries an aria-label.
func TestMapFolderInputsHaveLabels(t *testing.T) {
	t.Parallel()
	e := followEnv(t, "anilist")
	body := e.page("GET", mapPagePath(t, e), nil, 200).Body.String()
	idRe := regexp.MustCompile(`\sid="([^"]+)"`)
	for _, loc := range regexp.MustCompile(`<(?:input|select)\b[^>]*>`).FindAllStringIndex(body, -1) {
		tag := body[loc[0]:loc[1]]
		if strings.Contains(tag, `type="hidden"`) || strings.Contains(tag, "aria-label=") {
			continue
		}
		before := body[:loc[0]]
		if strings.LastIndex(before, "<label") > strings.LastIndex(before, "</label>") {
			continue
		}
		if m := idRe.FindStringSubmatch(tag); m != nil && strings.Contains(body, `for="`+m[1]+`"`) {
			continue
		}
		t.Errorf("no label for %s", tag)
	}
}

func TestGateCheckboxLabelsNameTheGate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings/gates", nil, 200).Body.String()
	for _, c := range []struct{ name, title string }{
		{"list_status.enabled", "List status"},
		{"format.enabled", "Specials, OVAs and movies"},
		{"list_progress.enabled", "List progress"},
		{"air_date.enabled", "Air-date window"},
		{"look_ahead.enabled", "Look-ahead limit"},
		{"run_caps.enabled", "Download limits"},
	} {
		re := regexp.MustCompile(`<label[^>]*><input type="checkbox" name="` + regexp.QuoteMeta(c.name) + `"[^>]*>([^<]*)</label>`)
		m := re.FindStringSubmatch(body)
		if m == nil || !strings.Contains(m[1], c.title) {
			t.Errorf("%s: label %q does not name %q", c.name, m, c.title)
		}
	}
}

// Content switches layout by the width of the page column, not the window: from 40rem of window the
// rail takes 13.5rem of it. And no 100vh: on a tablet it is the large viewport, under the toolbar.
func TestCSSPageContainer(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	if !regexp.MustCompile(`(?m)^main \{[^}]*container: page / inline-size;`).MatchString(css) {
		t.Error("main does not declare the inline-size container page")
	}
	for _, c := range []struct{ name, sel string }{
		{".stack-sm", ".stack-sm td[data-label]::before"},
		{"the week guide's agenda list", ".guide-day.empty:not([aria-current=\"date\"]) { display: none; }"},
		{"the month's agenda list", ".month { grid-template-columns: minmax(0, 1fr); }"},
	} {
		in := false
		for _, b := range mediaBlocks(css, "@container page (") {
			in = in || strings.Contains(b, c.sel)
		}
		if !in {
			t.Errorf("%s is not inside an @container page block", c.name)
		}
		for _, b := range mediaBlocks(css, "@media (max-width: 40rem) {") {
			if strings.Contains(b, c.sel) {
				t.Errorf("%s is still inside a viewport media block", c.name)
			}
		}
	}
	if strings.Contains(css, "100vh") {
		t.Error("app.css uses 100vh; use 100dvh")
	}
}

// The phone menu is a button that opens #site-menu as a popover, not a hidden checkbox.
func TestNavMenuIsAPopover(t *testing.T) {
	t.Parallel()
	burger := regexp.MustCompile(`<button type="button" class="nav-burger" popovertarget="site-menu" aria-label="Menu">`)
	menu := func(t *testing.T, body string) string {
		t.Helper()
		if !burger.MatchString(body) {
			t.Error(`no button[popovertarget="site-menu"] named "Menu"`)
		}
		if strings.Contains(body, "nav-toggle") {
			t.Error("the nav-toggle checkbox is still there")
		}
		_, after, ok := strings.Cut(body, `<div id="site-menu" popover>`)
		inside, _, _ := strings.Cut(after, "</header>")
		if !ok || !strings.Contains(inside, `<nav aria-label="Main">`) {
			t.Errorf("no #site-menu popover around the main nav: %s", body)
		}
		return inside
	}
	menu(t, newEnv(t).page("GET", "/", nil, 200).Body.String())

	a := newAuthEnv(t, nil)
	c, _ := a.login()
	rec := a.do("GET", "/", "", cookie(c))
	a.want(rec, http.StatusOK)
	if inside := menu(t, rec.Body.String()); !strings.Contains(inside, `action="/logout"`) {
		t.Error("the log out form is not inside #site-menu")
	}

	rec = a.do("GET", "/login", "")
	a.want(rec, http.StatusOK)
	if body := rec.Body.String(); strings.Contains(body, "popovertarget") || strings.Contains(body, "site-menu") {
		t.Error("the login page has a menu button")
	}
}

func TestCSSAccessibility(t *testing.T) {
	t.Parallel()
	css := readUI(t, "static/app.css")
	if m := regexp.MustCompile(`::placeholder\s*\{[^}]*opacity`).FindString(css); m != "" {
		t.Errorf("placeholder has opacity: %s", m)
	}
	// From 40.01rem the burger is hidden and the closed #site-menu popover is shown as the rail's column.
	wide := strings.Join(mediaBlocks(css, "@media (min-width: 40.01rem) {"), "\n")
	if !regexp.MustCompile(`(?m)^\s*\.nav-burger \{ display: none; \}`).MatchString(wide) {
		t.Error("the burger is not hidden from 40.01rem")
	}
	if !regexp.MustCompile(`(?m)^\s*#site-menu \{ display: flex;[^}]*position: static;`).MatchString(wide) {
		t.Error("#site-menu is not shown as a static column from 40.01rem")
	}
	if strings.Contains(css, "nav-toggle") {
		t.Error("app.css still styles the nav-toggle checkbox")
	}
	// The smallest targets are 24 px high: --target-min, used by the text button and the chip.
	// The root font is --t-base (.9375rem, 15 px), so 24 px is 1.6rem.
	if !strings.Contains(css, "--t-base: .9375rem;") || !strings.Contains(css, "--target-min: 1.6rem;") {
		t.Error("--target-min is not 24 px (1.6rem of the 15 px root)")
	}
	for _, sel := range []string{`button\.link`, `\.chip`} {
		if !regexp.MustCompile(`(?m)^` + sel + ` \{[^}]*min-height: var\(--target-min\)`).MatchString(css) {
			t.Errorf("%s lacks min-height var(--target-min)", sel)
		}
	}
}
