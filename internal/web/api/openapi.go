// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The OpenAPI 3.1 description of the JSON API (GET /api/openapi.json). It is generated from
// the route table of internal/web (Deps.Ops), so it cannot drift from the scopes the server
// enforces: each operation carries its scope as x-scope and as a security requirement.
// Request and response schemas are in docs/API.md; here they are open objects.

var pathParamRe = regexp.MustCompile(`\{([^}]+)\}`)

// Op is one operation of the description.
type Op struct {
	Method, Path string
	Need         store.Scope // empty: public
	Action       string
	Audit        []string
	Debug        bool
}

// OpenAPIDoc renders the description of ops.
func OpenAPIDoc(version string, ops []Op) map[string]any {
	paths := map[string]map[string]any{}
	for _, op := range ops {
		var params []any
		for _, m := range pathParamRe.FindAllStringSubmatch(op.Path, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true,
				"schema": map[string]any{"type": "string"}})
		}
		desc := "See docs/API.md."
		if op.Debug {
			desc = "Debug API. See docs/API.md."
		}
		o := map[string]any{
			"operationId": strings.ToLower(op.Method) + strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_", ".", "_").Replace(op.Path),
			"description": desc,
			"responses": map[string]any{
				"default": map[string]any{"description": "A JSON body, or {\"error\": \"…\"} on failure."},
			},
		}
		if len(params) > 0 {
			o["parameters"] = params
		}
		if op.Need == "" {
			o["security"] = []any{}
		} else {
			o["x-scope"] = string(op.Need)
			o["security"] = []any{map[string]any{"bearer": []string{string(op.Need)}}}
		}
		if op.Action != "" {
			o["x-audit-action"] = op.Action
		}
		if len(op.Audit) > 0 {
			o["x-audit-fields"] = op.Audit
		}
		if op.Method == "DELETE" && op.Path == "/api/downloads/{id}" {
			o["description"] = "Needs admin instead of act when ?delete_files is true. See docs/API.md."
		}
		if paths[op.Path] == nil {
			paths[op.Path] = map[string]any{}
		}
		paths[op.Path][strings.ToLower(op.Method)] = o
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "mimamori API", "version": version,
			"description": "JSON API of mimamori. Scopes are read < act < admin; a token with a scope includes the weaker ones."},
		"paths": paths,
		"components": map[string]any{"securitySchemes": map[string]any{
			"bearer": map[string]any{"type": "http", "scheme": "bearer",
				"description": "API token; the operation's security requirement names the scope it needs (read, act or admin)."},
		}},
	}
}

// OpenAPI is GET /api/openapi.json.
func (a *API) OpenAPI(w http.ResponseWriter, _ *http.Request) error {
	var ops []Op
	if a.Ops != nil {
		ops = a.Ops()
	}
	route.WriteJSON(w, http.StatusOK, OpenAPIDoc(a.Version, ops))
	return nil
}
