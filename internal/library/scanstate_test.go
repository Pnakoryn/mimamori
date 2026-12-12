// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestScanStaleFollowsCatalog(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, stale, err := ScanStale(ctx, st); err != nil || !stale {
		t.Fatalf("never scanned: stale=%v err=%v", stale, err)
	}
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, TitleRomaji: "Bocchi the Rock!", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	ss, _ := st.ListSeries(ctx)
	if err := saveScanState(ctx, st, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC), CatalogSignature(ss)); err != nil {
		t.Fatal(err)
	}
	if _, stale, _ := ScanStale(ctx, st); stale {
		t.Error("scanned against the current catalog, yet stale")
	}
	// A resync that changes nothing leaves the scan current; a new series makes it stale.
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, TitleRomaji: "Bocchi the Rock!", Progress: 3, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if _, stale, _ := ScanStale(ctx, st); stale {
		t.Error("a list-progress update made the scan stale")
	}
	if err := st.UpsertSeries(ctx, store.Series{ID: 2, TitleRomaji: "Sousou no Frieren", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if state, stale, _ := ScanStale(ctx, st); !stale || state.At.IsZero() {
		t.Errorf("a series was added: stale=%v state=%+v", stale, state)
	}
}
