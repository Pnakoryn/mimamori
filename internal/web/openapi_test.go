// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// registeredAPIRoutes returns "METHOD /api/path" for every /api route the server registers
// in the route table (apiRoutes), the public mux.HandleFunc(...) ones in server.go and the
// debug routes.
func registeredAPIRoutes(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*mux\.HandleFunc\("([A-Z]+ /api/[^"]*)"`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		out = append(out, m[1])
	}
	for _, r := range (&Server{}).apiRoutes() {
		out = append(out, r.Pattern)
	}
	for _, d := range debugRoutes {
		out = append(out, d.method+" "+debugPrefix+d.path)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestOpenAPIRouteCoverage: every registered /api route is in the description and the
// description has nothing else; the scope of each operation is the route table's.
func TestOpenAPIRouteCoverage(t *testing.T) {
	t.Parallel()
	a := newAuthEnv(t, nil)
	c, _ := a.login()
	rec := a.do("GET", "/api/openapi.json", "", func(r *http.Request) { r.AddCookie(c) })
	if rec.Code != 200 {
		t.Fatalf("GET /api/openapi.json: %d %s", rec.Code, rec.Body)
	}
	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]map[string]struct {
			Scope string `json:"x-scope"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Errorf("openapi = %q", doc.OpenAPI)
	}
	described := map[string]string{}
	for path, item := range doc.Paths {
		for method, op := range item {
			described[strings.ToUpper(method)+" "+path] = op.Scope
		}
	}
	scopes := a.srv.routeScopes()
	var missing, extra []string
	registered := registeredAPIRoutes(t)
	for _, r := range registered {
		sc, ok := described[r]
		if !ok {
			missing = append(missing, r)
			continue
		}
		if r == "POST /api/auth/login" {
			continue
		}
		if want := string(scopes[r]); sc != want {
			t.Errorf("%s: x-scope %q, route table %q", r, sc, want)
		}
	}
	for r := range described {
		if !slices.Contains(registered, r) {
			extra = append(extra, r)
		}
	}
	slices.Sort(extra)
	if len(missing)+len(extra) > 0 {
		t.Errorf("registered but not described: %v\ndescribed but not registered: %v", missing, extra)
	}
	if len(registered) < 50 {
		t.Errorf("only %d routes found in server.go: the scan is broken", len(registered))
	}
}

// TestOpenAPIServedValid validates the description served from the route table against the
// official OpenAPI 3.1 schema (api/testdata) and checks that its operation IDs are unique,
// which the schema cannot express. internal/web/api's TestOpenAPIValid covers each shape of
// operation; this test covers the real table.
func TestOpenAPIServedValid(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(api.OpenAPIDoc("test", openAPIOps()))
	if err != nil {
		t.Fatal(err)
	}
	schemaRaw, err := os.ReadFile("api/testdata/openapi-3.1-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaRaw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	const id = "https://spec.openapis.org/oas/3.1/schema/2022-10-07"
	if err := c.AddResource(id, schemaDoc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(id)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Validate(inst); err != nil {
		t.Errorf("not a valid OpenAPI 3.1 document: %v", err)
	}

	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for path, item := range doc.Paths {
		for method, op := range item {
			if prev, dup := seen[op.OperationID]; dup {
				t.Errorf("operationId %q used by %s and %s %s", op.OperationID, prev, method, path)
			}
			seen[op.OperationID] = method + " " + path
		}
	}
}
