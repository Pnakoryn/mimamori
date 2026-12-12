// SPDX-License-Identifier: GPL-3.0-or-later

package storetest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func open(t *testing.T, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// A seeded directory must be indistinguishable from a fresh one: same schema version,
// integrity ok, and no state shared between copies.
func TestDirIsFreshlyMigratedAndIndependent(t *testing.T) {
	ctx := context.Background()
	fresh := open(t, t.TempDir())
	want, err := fresh.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, b := open(t, storetest.Dir(t)), open(t, storetest.Dir(t))
	for _, st := range []*store.Store{a, b} {
		got, err := st.SchemaVersion(ctx)
		if err != nil || got != want {
			t.Fatalf("schema version %d, %v; want %d", got, err, want)
		}
		if problems, err := st.IntegrityCheck(ctx); err != nil || len(problems) > 0 {
			t.Fatalf("integrity: %v %v", problems, err)
		}
	}
	if err := a.SetSettingJSON(ctx, "storetest", "a"); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := b.GetSettingJSON(ctx, "storetest", &v); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a write to one copy is visible in another: %q, %v", v, err)
	}
}
