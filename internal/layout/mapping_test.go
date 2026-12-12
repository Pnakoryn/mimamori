// SPDX-License-Identifier: GPL-3.0-or-later

package layout

import (
	"context"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func ip(n int) *int { return &n }

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func add(t *testing.T, st *store.Store, id int64, title, format string, year int) {
	t.Helper()
	err := st.UpsertSeries(context.Background(), store.Series{ID: id, TitleRomaji: title, Format: format, SeasonYear: ip(year)})
	if err != nil {
		t.Fatal(err)
	}
}

func sequel(t *testing.T, st *store.Store, from, to int64, typ string) {
	t.Helper()
	ctx := context.Background()
	err := st.WithTx(ctx, func(tx *store.Tx) error {
		return tx.ReplaceRelations(ctx, from, []store.Relation{{Namespace: "anilist", RelatedID: itoa(to), RelationType: typ}})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func itoa(n int64) string { return string(rune('0'+n/10)) + string(rune('0'+n%10)) }

func mapping(t *testing.T, st *store.Store, id int64) store.ShowMapping {
	t.Helper()
	s, err := st.GetSeries(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s.ShowMapping
}

func TestDeriveFranchise(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show: One", "TV", 2020)
	add(t, st, 12, "Show Two", "TV", 2022)
	add(t, st, 13, "Show OVA", "OVA", 2021)
	add(t, st, 14, "Show Movie", "MOVIE", 2023)
	add(t, st, 15, "Lonely", "TV", 2019)
	sequel(t, st, 11, 12, "SEQUEL")
	sequel(t, st, 12, 13, "SEQUEL")
	sequel(t, st, 13, 14, "SEQUEL")
	n, err := Derive(ctx, st)
	if err != nil || n != 5 {
		t.Fatalf("Derive = %d, %v", n, err)
	}
	for id, want := range map[int64]struct {
		title  string
		season *int
	}{11: {"Show One", ip(1)}, 12: {"Show One", ip(2)}, 13: {"Show One", ip(0)}, 14: {"Show Movie", nil}, 15: {"Lonely", ip(1)}} {
		m := mapping(t, st, id)
		if m.Title != want.title || m.Source != "auto" || (m.Season == nil) != (want.season == nil) ||
			(m.Season != nil && *m.Season != *want.season) {
			t.Errorf("series %d: %+v, want %+v", id, m, want)
		}
	}
	if n, _ := Derive(ctx, st); n != 0 {
		t.Errorf("second Derive changed %d", n)
	}
}

func TestDeriveKeepsManual(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show", "TV", 2020)
	if err := st.SetShowMapping(ctx, 11, store.ShowMapping{Title: "Mine", Season: ip(3), EpOffset: 12, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	if m := mapping(t, st, 11); m.Title != "Mine" || *m.Season != 3 || m.EpOffset != 12 || m.Source != "manual" {
		t.Errorf("manual mapping changed: %+v", m)
	}
	// An upsert leaves it alone too.
	add(t, st, 11, "Show", "TV", 2020)
	if m := mapping(t, st, 11); m.Title != "Mine" {
		t.Errorf("upsert overwrote: %+v", m)
	}
}

func TestSanitizeName(t *testing.T) {
	if got := SanitizeName(`Re:Zero  kara?`); got != "ReZero kara" {
		t.Errorf("got %q", got)
	}
}

// A relation to an AniList ID that is not in the catalog must not link to a series whose
// service ID merely equals that number but which has external IDs of its own.
func TestDeriveAniListFallbackSkipsSeriesWithIDs(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Alpha", "TV", 2020)
	add(t, st, 12, "Other", "TV", 2021)
	if err := st.PutExternalID(ctx, store.ExternalID{Namespace: "mal", ID: "5", SeriesID: 12, Source: "list:mal"}); err != nil {
		t.Fatal(err)
	}
	sequel(t, st, 11, 12, "SEQUEL")
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	if m := mapping(t, st, 12); m.Title != "Other" || *m.Season != 1 {
		t.Errorf("unrelated series was merged into the franchise: %+v", m)
	}
}

func TestDeriveSkipsMusicAndUnknownFormat(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show", "TV", 2020)
	add(t, st, 12, "Show Song", "MUSIC", 2020)
	add(t, st, 13, "Show Unknown", "", 2021)
	add(t, st, 14, "Show Two", "TV", 2022)
	sequel(t, st, 11, 12, "SEQUEL")
	sequel(t, st, 12, 13, "SEQUEL")
	sequel(t, st, 13, 14, "SEQUEL")
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{12, 13} {
		if m := mapping(t, st, id); m.Source != "" || m.Season != nil || m.Title != "" {
			t.Errorf("series %d mapped: %+v", id, m)
		}
	}
	if m := mapping(t, st, 11); m.Season == nil || *m.Season != 1 {
		t.Errorf("series 11: %+v", m)
	}
	if m := mapping(t, st, 14); m.Season == nil || *m.Season != 2 {
		t.Errorf("series 14: %+v", m)
	}
}

// A MUSIC or unknown-format series that an earlier Derive mapped as auto loses that mapping.
func TestDeriveClearsStaleAutoMapping(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show", "TV", 2020)
	add(t, st, 12, "Show Song", "MUSIC", 2020)
	add(t, st, 13, "Show Unknown", "", 2021)
	add(t, st, 14, "Show Two", "TV", 2022)
	for id, season := range map[int64]int{11: 1, 12: 2, 13: 3, 14: 4} {
		if _, err := st.SetShowMappingAuto(ctx, id, store.ShowMapping{Title: "Show", Season: ip(season)}); err != nil {
			t.Fatal(err)
		}
	}
	sequel(t, st, 11, 12, "SEQUEL")
	sequel(t, st, 12, 13, "SEQUEL")
	sequel(t, st, 13, 14, "SEQUEL")
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{12, 13} {
		if m := mapping(t, st, id); m.Source != "" || m.Season != nil || m.Title != "" || m.EpOffset != 0 {
			t.Errorf("series %d keeps a stale mapping: %+v", id, m)
		}
	}
	if m := mapping(t, st, 14); m.Season == nil || *m.Season != 2 {
		t.Errorf("series 14: %+v", m)
	}
}

func TestSetShowMappingAutoKeepsManual(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Show", "TV", 2020)
	if err := st.SetShowMapping(ctx, 11, store.ShowMapping{Title: "Mine", Season: ip(3), Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	wrote, err := st.SetShowMappingAuto(ctx, 11, store.ShowMapping{Title: "Auto", Season: ip(1)})
	if err != nil || wrote {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
	if m := mapping(t, st, 11); m.Title != "Mine" || *m.Season != 3 || m.Source != "manual" {
		t.Errorf("manual mapping changed: %+v", m)
	}
}

func TestTitleMarkerSkipsPartAndCour(t *testing.T) {
	for _, title := range []string{"Shingeki no Kyojin: The Final Season Part 2", "86 Part 2", "Foo Cour 2"} {
		if n, _, ok := titleMarker(title); ok {
			t.Errorf("titleMarker(%q) = %d, want no marker", title, n)
		}
	}
	if n, trailing, ok := titleMarker("Mob Psycho 100 3"); !ok || n != 3 || !trailing {
		t.Errorf("trailing number lost: %d %v %v", n, trailing, ok)
	}
}
