// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// settingsNavRows are the rows of the Settings tabs in body: the aria-label of each
// nav.subnav named "Settings: ...", with the titles of its links in order and the current one.
type settingsNavRow struct {
	Label   string
	Titles  []string
	Current []string
}

var (
	subnavRe  = regexp.MustCompile(`(?s)<nav class="subnav[^"]*" aria-label="(Settings: [^"]+)">(.*?)</nav>`)
	tabLinkRe = regexp.MustCompile(`<a href="[^"]+"( aria-current="page")?>([^<]+)</a>`)
)

func settingsNavRows(t *testing.T, body string) []settingsNavRow {
	t.Helper()
	var out []settingsNavRow
	for _, m := range subnavRe.FindAllStringSubmatch(mainOf(t, body), -1) {
		row := settingsNavRow{Label: m[1]}
		for _, a := range tabLinkRe.FindAllStringSubmatch(m[2], -1) {
			row.Titles = append(row.Titles, a[2])
			if a[1] != "" {
				row.Current = append(row.Current, a[2])
			}
		}
		out = append(out, row)
	}
	return out
}

func TestSettingsTabsInTwoGroups(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := e.page("GET", "/settings", nil, http.StatusOK).Body.String()
	if !strings.Contains(body, "<h1>Overview</h1>") {
		t.Errorf("GET /settings has no Overview heading:\n%s", mainOf(t, body))
	}
	rows := settingsNavRows(t, body)
	if len(rows) != 2 {
		t.Fatalf("%d Settings tab rows, want 2: %+v", len(rows), rows)
	}
	want := []settingsNavRow{
		{Label: "Settings: Connections", Titles: []string{"Overview", "Lists", "Download client", "Release sources", "Library", "Notifications"}},
		{Label: "Settings: Behaviour", Titles: []string{"What to download", "Quality", "System"}},
	}
	for i, w := range want {
		if rows[i].Label != w.Label || strings.Join(rows[i].Titles, "|") != strings.Join(w.Titles, "|") {
			t.Errorf("row %d = %q %q, want %q %q", i, rows[i].Label, rows[i].Titles, w.Label, w.Titles)
		}
	}
	// Each row is led by its visible group label.
	for _, g := range []string{"Connections", "Behaviour"} {
		if !strings.Contains(body, `<span class="subnav-label">`+g+`</span>`) {
			t.Errorf("no visible group label %q", g)
		}
	}
	if cur := slices.Concat(rows[0].Current, rows[1].Current); strings.Join(cur, "|") != "Overview" {
		t.Errorf("current tabs %q, want only Overview", cur)
	}
}

func TestSettingsTabCurrentPerPage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for path, want := range map[string]string{
		"/settings/system":    "System",
		"/settings/downloads": "What to download",
		"/settings/gates":     "What to download",
		"/settings/quality":   "Quality",
		"/groups":             "Quality",
		"/rules":              "Quality",
	} {
		body := e.page("GET", path, nil, http.StatusOK).Body.String()
		var cur []string
		for _, r := range settingsNavRows(t, body) {
			cur = append(cur, r.Current...)
		}
		if strings.Join(cur, "|") != want {
			t.Errorf("%s: current tabs %q, want %q", path, cur, want)
		}
	}
	body := e.page("GET", "/settings/system", nil, http.StatusOK).Body.String()
	if !strings.Contains(body, "<h1>System</h1>") || !strings.Contains(body, "<title>System") {
		t.Errorf("System has no System heading and title:\n%s", mainOf(t, body))
	}
}

// Every tab's URL answers with its page: every settings page exists.
func TestSettingsTabsAnswer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, tab := range settingsTabs {
		e.page("GET", tab.Path, nil, http.StatusOK)
	}
}

func TestLinkLabelNamesTheSettingsPage(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/settings/lists#c-anilist": "Open Lists",
		"/settings/system#server":   "Open System",
		"/settings":                 "Open Settings",
		"/settings/mode":            "Open Settings",
	} {
		if got := linkLabel(path); got != want {
			t.Errorf("linkLabel(%q) = %q, want %q", path, got, want)
		}
	}
}
