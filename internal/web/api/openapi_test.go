// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// testOps has every shape of operation the route table of internal/web produces: public,
// each scope, path parameters, audit action and fields, a debug route and the download
// delete whose scope depends on the request. internal/web's TestOpenAPIRouteCoverage
// checks the real table against the served description.
var testOps = []Op{
	{Method: "POST", Path: "/api/auth/login"},
	{Method: "GET", Path: "/api/status", Need: store.ScopeRead},
	{Method: "GET", Path: "/api/series/{id}", Need: store.ScopeRead},
	{Method: "PATCH", Path: "/api/series/{id}", Need: store.ScopeAct, Action: "series.patch", Audit: []string{"monitored", "policy"}},
	{Method: "DELETE", Path: "/api/series/{id}/ids/{namespace}/{external_id}", Need: store.ScopeAct, Action: "external_id.detach"},
	{Method: "DELETE", Path: "/api/downloads/{id}", Need: store.ScopeAct, Action: "download.delete"},
	{Method: "PUT", Path: "/api/presets/download", Need: store.ScopeAdmin, Action: "settings.downloads", Audit: []string{"preset", "per_day"}},
	{Method: "GET", Path: "/api/openapi.json", Need: store.ScopeRead},
	{Method: "GET", Path: "/api/debug/plan", Need: store.ScopeRead, Debug: true},
}

// TestOpenAPIValid validates the description against the official OpenAPI 3.1 schema
// (testdata/openapi-3.1-schema.json, from spec.openapis.org/oas/3.1/schema/2022-10-07) and
// checks that operation IDs are unique, which the schema cannot express.
func TestOpenAPIValid(t *testing.T) {
	raw, err := json.Marshal(OpenAPIDoc("test", testOps))
	if err != nil {
		t.Fatal(err)
	}
	schemaRaw, err := os.ReadFile("testdata/openapi-3.1-schema.json")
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
