// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
)

// The diagnostics section (docs/adr/0006-simple-to-run.md §8): the hub /diagnostics, linked
// from the footer of every page, and the pages it lists are always served. Engine details on
// the default pages sit in collapsed <details> blocks of their templates.

// localPath reports whether p is a path on this server (and not a URL to somewhere else).
func localPath(p string) bool {
	// "//host" and "/\host" are other hosts to a browser; a backslash or line break anywhere is refused.
	if len(p) == 0 || p[0] != '/' || (len(p) > 1 && (p[1] == '/' || p[1] == '\\')) || strings.ContainsAny(p, "\\\r\n") {
		return false
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "" && u.Host == ""
}

// diagnosticsPage is one entry of the hub.
type diagnosticsPage struct{ Name, Href, About string }

var diagnosticsPages = []diagnosticsPage{
	{"Doctor", "/doctor", "Every setup check with its details."},
	{"Runs", "/runs", "What each run did, with charts, and the decisions behind it."},
	{"Preview", "/plan", "Preview what the next run would pick, with the query budget and the decision for every release."},
	{"Rules", "/rules", "Rules that discard, select or prefer releases."},
	{"Group priority", "/groups", "Preferred release groups, globally and per series."},
	{"Download gates", "/settings/gates", "The chain that decides which missing episodes are downloaded."},
	{"Agent activity", "/diagnostics/activity", "What API tokens and other agents did."},
	{"Unidentified releases", "/diagnostics/unidentified", "Releases of the latest runs that matched no series, with a pin button."},
	{"Other ID conflicts", "/diagnostics/conflicts", "Conflicts between the sources that do not hold planning."},
}

func (s *Server) diagnosticsHub(w http.ResponseWriter, r *http.Request) error {
	s.render(w, r, http.StatusOK, "diagnostics", "Diagnostics", "diagnostics", diagnosticsPages)
	return nil
}
