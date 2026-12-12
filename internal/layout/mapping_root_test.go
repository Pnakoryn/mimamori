// SPDX-License-Identifier: GPL-3.0-or-later

package layout

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func cacheMedia(t *testing.T, st *store.Store, id int64, format string, year int, title string, prequels ...int64) {
	t.Helper()
	err := st.UpsertAniListMedia(context.Background(), []store.AniListMedia{
		{AniListID: id, Format: format, SeasonYear: ip(year), TitleRomaji: title, Prequels: prequels}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFranchiseRootFromCache(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Honzuki no Gekokujou: Ryoushu no Youjo", "TV", 2026)
	sequel(t, st, 11, 93, "PREQUEL")
	seasonFiles(t, st, 11, 4, 3)
	cacheMedia(t, st, 93, "TV", 2024, "Honzuki no Gekokujou: Shisho ni Naru Tame ni wa Shudan wo Erandeiraremasen 3rd Season", 92)
	cacheMedia(t, st, 92, "OVA", 2023, "Honzuki OVA", 91)
	const root = "Honzuki no Gekokujou Shisho ni Naru Tame ni wa Shudan wo Erandeiraremasen"
	cacheMedia(t, st, 91, "TV", 2019, "Honzuki no Gekokujou: Shisho ni Naru Tame ni wa Shudan wo Erandeiraremasen")

	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	m := mapping(t, st, 11)
	if m.Title != root || m.Season == nil || *m.Season != 4 {
		t.Fatalf("mapping = %+v", m)
	}
	rel, ok, err := FolderFor(ctx, st, 11)
	if want := root + " (2019)/Season 04"; err != nil || !ok || rel != want {
		t.Fatalf("FolderFor = %q, %v, %v; want %q", rel, ok, err, want)
	}
}

func TestManualMappingTakesRootYear(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Youjo Senki II", "TV", 2026)
	sequel(t, st, 11, 97, "PREQUEL")
	cacheMedia(t, st, 97, "TV", 2017, "Youjo Senki")
	if err := st.SetShowMapping(ctx, 11, store.ShowMapping{Title: "Youjo Senki", Season: ip(2), Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	rel, ok, err := FolderFor(ctx, st, 11)
	if want := "Youjo Senki (2017)/Season 02"; err != nil || !ok || rel != want {
		t.Fatalf("FolderFor = %q, %v, %v; want %q", rel, ok, err, want)
	}
}

func TestNoCachedRootKeepsStrippedTitle(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Youjo Senki II", "TV", 2026)
	sequel(t, st, 11, 97, "PREQUEL")
	seasonFiles(t, st, 11, 2, 3)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	rel, ok, err := FolderFor(ctx, st, 11)
	if want := "Youjo Senki/Season 02"; err != nil || !ok || rel != want {
		t.Fatalf("FolderFor = %q, %v, %v; want %q", rel, ok, err, want)
	}
}

func TestRootFromCatalogSeriesOfOtherComponent(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	// The root's title differs from the stripped title of 13, so only the
	// root lookup can produce it.
	add(t, st, 11, "Shingeki", "TV", 2019)
	add(t, st, 13, "Attack 3rd Season", "TV", 2022)
	sequel(t, st, 13, 12, "PREQUEL") // 12 is cached only; its prequel is the catalog's 11
	seasonFiles(t, st, 13, 3, 3)
	cacheMedia(t, st, 12, "TV", 2020, "Attack 2nd Season", 11)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	m := mapping(t, st, 13)
	if m.Title != "Shingeki" || m.Season == nil || *m.Season != 3 {
		t.Fatalf("mapping = %+v", m)
	}
	rel, ok, err := FolderFor(ctx, st, 13)
	if want := "Shingeki (2019)/Season 03"; err != nil || !ok || rel != want {
		t.Fatalf("FolderFor = %q, %v, %v; want %q", rel, ok, err, want)
	}
}

func TestDeriveEmptySanitizedTitleClearsAuto(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show", "TV", 2020)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	if m := mapping(t, st, 11); m.Source != store.ShowSourceAuto {
		t.Fatalf("first mapping = %+v", m)
	}
	add(t, st, 11, "...", "TV", 2020)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	if m := mapping(t, st, 11); m.Title != "" || m.Source == store.ShowSourceAuto {
		t.Fatalf("mapping after empty title = %+v", m)
	}
	add(t, st, 12, "...", "TV", 2021)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	if m := mapping(t, st, 12); m.Title != "" || m.Source == store.ShowSourceAuto {
		t.Fatalf("new series mapping = %+v", m)
	}
}
