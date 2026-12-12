// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"slices"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/config"
)

// pendingRestart lists what waits for a restart: the dotted key of every restart setting whose
// stored value differs from the value in force since start, and "listen" when the config file
// holds another address than the one the server listens on. started is the config the server
// was built from, eff the one with the stored settings laid over it, storedListen the listen
// address in the config file ("" when unknown).
func pendingRestart(started, eff *config.Config, storedListen string) []string {
	var out []string
	if storedListen != "" && storedListen != started.Listen {
		out = append(out, "listen")
	}
	for _, k := range config.SettingKeys() {
		if config.SettingNeedsRestart(k) && started.FormatSetting(k) != eff.FormatSetting(k) {
			out = append(out, k)
		}
	}
	return out
}

// serverView is the Server card of Settings > System.
type serverView struct {
	Pending []string
	// Listen is the address in force; NewListen the stored one when it differs ("" otherwise).
	Listen, NewListen string
	DataDir           string
	CanRestart        bool
}

func (s *Server) serverState(eff *config.Config) serverView {
	v := serverView{Listen: s.o.Config.Listen, DataDir: s.o.Config.DataDir, CanRestart: s.o.Restart != nil}
	stored := ""
	if s.o.StoredListen != nil {
		stored, _ = s.o.StoredListen()
	}
	v.Pending = pendingRestart(s.o.Config, eff, stored)
	if stored != "" && stored != v.Listen {
		v.NewListen = stored
	}
	return v
}

// restartNames names, in the owner's words, every setting that can wait for a restart (the
// keys pendingRestart returns). Several keys may share a name: the notice counts names, not
// keys. TestRestartNamesCoverEveryKey fails when a restart setting has none.
var restartNames = map[string]string{
	"listen":                  "Listen address",
	"client":                  "Download client",
	"qbittorrent.category":    "qBittorrent category",
	"qbittorrent.path_map":    "qBittorrent folder mapping",
	"nyaa.base_url":           "nyaa address",
	"nyaa.min_interval":       "nyaa request pace",
	"nyaa.filter":             "nyaa filter",
	"animetosho.enabled":      "AnimeTosho fallback",
	"animetosho.base_url":     "AnimeTosho address",
	"animetosho.min_interval": "AnimeTosho request pace",
	"sources":                 "Release sources",
	"metadata":                "Metadata providers",
	"lists":                   "Lists",
	"media_servers":           "Media server",
	"backup.enabled":          "Backup schedule",
	"backup.interval":         "Backup schedule",
	"backup.keep":             "Backup schedule",
	"backup.dir":              "Backup folder",
	"backup.include_secrets":  "Backups with secrets",
	"auth.session_ttl":        "Sign-in duration",
	"auth.cookie_secure":      "Secure sign-in cookie",
	"auth.login_max_failures": "Sign-in attempt limit",
	"auth.login_window":       "Sign-in attempt limit",
	"api.mcp":                 "MCP endpoint",
}

// restartKeys lists every key pendingRestart can return: "listen" and each restart setting.
func restartKeys() []string {
	out := []string{"listen"}
	for _, k := range config.SettingKeys() {
		if config.SettingNeedsRestart(k) {
			out = append(out, k)
		}
	}
	return out
}

// restartSentence says in words what waits for a restart ("" when nothing does): the first
// named change and how many more, e.g. "Backup schedule and 2 more changes apply after a
// restart." A key without a name counts as "1 other setting".
func restartSentence(pending []string) string {
	var names []string
	other := 0
	for _, k := range pending {
		n, ok := restartNames[k]
		switch {
		case !ok:
			other++
		case !slices.Contains(names, n):
			names = append(names, n)
		}
	}
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	switch {
	case len(names) == 0 && other == 0:
		return ""
	case len(names) == 0:
		verb := "apply"
		if other == 1 {
			verb = "applies"
		}
		return plural(other, "other setting", "other settings") + " " + verb + " after a restart."
	}
	more := len(names) - 1 + other
	if more == 0 {
		return names[0] + " applies after a restart."
	}
	return names[0] + " and " + plural(more, "more change", "more changes") + " apply after a restart."
}

// restartNotice is the notice under the Settings tabs (the "restartnotice" partial).
type restartNotice struct {
	Text       string // what waits for a restart; empty: nothing does and no notice is shown
	CanRestart bool   // the service can restart itself: the notice offers "Restart now"
	NewListen  string // the listen address after the restart ("" when it does not change)
	CSRF       string
	// Embedded: the download client in force is the built-in engine, which runs inside the
	// service and stops with it, so its downloads pause during the restart.
	Embedded bool
	// Script loads restart.js: the page holds a restart form (the notice's or System's).
	Script bool
}

// restartNoticeFor is the notice of a Settings page; name is the page's template.
func (s *Server) restartNoticeFor(eff *config.Config, name, csrf string) *restartNotice {
	v := s.serverState(eff)
	n := &restartNotice{Text: restartSentence(v.Pending), CanRestart: v.CanRestart, NewListen: v.NewListen, CSRF: csrf}
	n.Embedded = s.o.Config.Client["type"] == "embedded"
	n.Script = n.CanRestart && (n.Text != "" || name == "system")
	return n
}
