// SPDX-License-Identifier: GPL-3.0-or-later

package follow

import (
	"context"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/animelist/animelisttest"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/metadata/metadatatest"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestAddLibrary(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l := listsync.New(animelisttest.NewFake(animelist.Account{ID: "a", Name: "a"}), []string{"CURRENT"})
	l.Metadata = []metadata.Provider{metadatatest.NewFake(metadatatest.Sample()...)}
	svc := &Service{Store: st, Lists: l}

	id := metadatatest.Sample()[0].ID
	anilistID, err := strconv.ParseInt(id.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.AddLibrary(ctx, anilistID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Added || got.SeriesID == 0 || got.SeriesTitle == "" {
		t.Fatalf("got %+v", got)
	}
	again, err := svc.AddLibrary(ctx, anilistID)
	if err != nil || again.Added || again.SeriesID != got.SeriesID {
		t.Fatalf("again = %+v, %v", again, err)
	}
}
