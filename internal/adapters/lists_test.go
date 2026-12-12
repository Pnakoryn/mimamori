// SPDX-License-Identifier: GPL-3.0-or-later

package adapters

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// The token stored through the web UI or `auth anilist` is found under the section name when
// the configuration sets none, and a missing token is reported as such.
func TestDefaultListStoredToken(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	vault, err := secrets.Open(st, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := DefaultLists(&cfg)[0]
	name := provider.SecretName(inst, "token")
	if got, err := secrets.Value(ctx, vault, &cfg, name); err != nil || got != "" {
		t.Fatalf("before saving: %q, %v", got, err)
	}
	if err := vault.Set(ctx, name, "stored-token", "test"); err != nil {
		t.Fatal(err)
	}
	if got, err := secrets.Value(ctx, vault, &cfg, name); err != nil || got != "stored-token" {
		t.Fatalf("after saving: %q, %v", got, err)
	}
}
