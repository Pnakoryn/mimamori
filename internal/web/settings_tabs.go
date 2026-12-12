// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"strings"
)

// The Settings pages: nine pages in two groups, Overview is the one "Settings"
// opens. The tabs ("settingsnav") are drawn from settingsTabs in this order.
const (
	overviewPath      = "/settings"
	systemPath        = "/settings/system"
	listsPath         = "/settings/lists"
	clientPath        = "/settings/client"
	sourcesPagePath   = "/settings/sources"
	libraryPath       = "/settings/library"
	notificationsPath = "/settings/notifications"
)

// settingsTab is one Settings page: the key a page passes to "settingsnav", its title and URL,
// and the group its tab is shown in.
type settingsTab struct {
	Key, Title, Path, Group string
}

var settingsTabs = []settingsTab{
	{"overview", "Overview", overviewPath, "Connections"},
	{"lists", "Lists", listsPath, "Connections"},
	{"client", "Download client", clientPath, "Connections"},
	{"sources", "Release sources", sourcesPagePath, "Connections"},
	{"library", "Library", libraryPath, "Connections"},
	{"notifications", "Notifications", notificationsPath, "Connections"},
	{"downloads", "What to download", "/settings/downloads", "Behaviour"},
	{"quality", "Quality", "/settings/quality", "Behaviour"},
	{"system", "System", systemPath, "Behaviour"},
}

// settingsGroup is one row of the Settings tabs.
type settingsGroup struct {
	Label string
	Tabs  []settingsTab
}

// settingsGroups is settingsTabs split by group, in order: the "settingsnav" rows.
func settingsGroups() []settingsGroup {
	var out []settingsGroup
	for _, t := range settingsTabs {
		if n := len(out); n == 0 || out[n-1].Label != t.Group {
			out = append(out, settingsGroup{Label: t.Group})
		}
		out[len(out)-1].Tabs = append(out[len(out)-1].Tabs, t)
	}
	return out
}

// settingsTabKey is the tab a page key marks current: the pages behind a tab's own second row
// (or reached from it) count as that tab.
func settingsTabKey(key string) string {
	switch key {
	case "gates":
		return "downloads"
	case "groups", "rules":
		return "quality"
	}
	return key
}

// settingsTabTitle is the title of the Settings page at path (the fragment ignored), "" when
// no tab has that path.
func settingsTabTitle(path string) string {
	path, _, _ = strings.Cut(path, "#")
	path, _, _ = strings.Cut(path, "?")
	for _, t := range settingsTabs {
		if t.Path == path {
			return t.Title
		}
	}
	return ""
}
