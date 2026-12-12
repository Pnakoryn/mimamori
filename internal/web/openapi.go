// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"strings"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// openAPIOps lists the /api operations of the OpenAPI description (internal/web/api): the
// public login, the scoped routes of the table, and the debug routes under their
// /api/debug/ paths. The /api/debug/ catch-all is left out.
func openAPIOps() []api.Op {
	ops := []api.Op{{Method: "POST", Path: "/api/auth/login"}}
	for _, r := range (&Server{}).apiRoutes() {
		method, path, _ := strings.Cut(r.Pattern, " ")
		if !strings.HasPrefix(path, "/api/") {
			continue
		}
		ops = append(ops, api.Op{Method: method, Path: path, Need: r.Need, Action: r.Action, Audit: r.Audit})
	}
	for _, d := range debugRoutes {
		ops = append(ops, api.Op{Method: d.method, Path: debugPrefix + d.path, Need: d.need, Action: d.action, Debug: true})
	}
	return ops
}
