// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// An inline credential in an instance table was never used (adapters read credentials from
// the environment or the secret store), so the import drops it instead of storing a secret
// in a plain settings row, and says so in the marker.
func TestImportDropsInlineInstanceCredentials(t *testing.T) {
	in := newInstall(t)
	in.write(t, strings.Replace(in.configFile("http://qb:8080"), "limit = 50", "limit = 50\napi_key = \"SEKRET123\"", 1))
	_, eff, st := in.start(t)
	ctx := context.Background()
	rows, err := st.ListSettings(ctx, []string{"sources"})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(rows["sources"]); strings.Contains(got, "SEKRET123") || !strings.Contains(got, "prowlarr") {
		t.Errorf("stored sources = %s, want the table without its api_key", got)
	}
	if len(eff.Sources) != 1 || eff.Sources[0]["api_key"] != nil {
		t.Errorf("sources in force = %v", eff.Sources)
	}
	m, ok, err := Imported(ctx, st)
	if err != nil || !ok || !slices.Equal(m.Dropped, []string{"sources[prowlarr].api_key"}) {
		t.Errorf("marker %+v %v %v, want the dropped credential named", m, ok, err)
	}
}

// Storing an instance table that carries a credential is refused.
func TestStoreRefusesInlineInstanceCredentials(t *testing.T) {
	in := newInstall(t)
	in.write(t, `data_dir = "`+in.dataDir+`"`+"\n")
	_, eff, st := in.start(t)
	ctx := context.Background()
	_, _, err := Set(ctx, st, eff, "sources", `[{"type":"torznab","name":"prowlarr","url":"http://prowlarr:9696/1/api","api_key":"SEKRET123"}]`, SetOptions{})
	if err == nil || !strings.Contains(err.Error(), "sources[prowlarr].api_key") {
		t.Fatalf("Set with an inline api_key: %v, want it refused", err)
	}
	if rows, _ := st.ListSettings(ctx, []string{"sources"}); len(rows) != 0 {
		t.Errorf("stored %s", rows["sources"])
	}
	if _, _, err := Set(ctx, st, eff, "sources", `[{"type":"torznab","name":"prowlarr","url":"http://prowlarr:9696/1/api"}]`, SetOptions{}); err != nil {
		t.Errorf("Set without the credential: %v", err)
	}
}
