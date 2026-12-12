// SPDX-License-Identifier: GPL-3.0-or-later
package layout

import (
	"context"
	"fmt"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// seasonFiles records n present files of series id whose parser read season season.
func seasonFiles(t *testing.T, st *store.Store, id int64, season, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		f := store.LocalFile{Path: fmt.Sprintf("s%d/f%d-%d.mkv", id, season, i), SeriesID: &id, Status: store.FilePresent,
			EpFrom: fp(float64(i)), EpTo: fp(float64(i)), ParsedJSON: fmt.Sprintf(`{"season":%d}`, season)}
		if season == 0 {
			f.ParsedJSON = "{}"
		}
		if err := st.UpsertLocalFile(context.Background(), f); err != nil {
			t.Fatal(err)
		}
	}
}

// episodes sets the episode count of series id.
func episodes(t *testing.T, st *store.Store, id int64, n int) {
	t.Helper()
	s, err := st.GetSeries(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	s.Episodes = &n
	if err := st.UpsertSeries(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

func TestDeriveSequelSeasons(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	// IDs 89..99 are prequels outside the catalog.
	add(t, st, 11, "Youjo Senki II", "TV", 2026)
	sequel(t, st, 11, 97, "PREQUEL")
	seasonFiles(t, st, 11, 2, 6)
	add(t, st, 21, "Honzuki no Gekokujou: Ryoushu no Youjo", "TV", 2026)
	sequel(t, st, 21, 96, "PREQUEL")
	seasonFiles(t, st, 21, 4, 3)
	add(t, st, 31, "Tensei Shitara Slime Datta Ken 4th Season Part 1 & 2", "TV", 2026)
	sequel(t, st, 31, 95, "PREQUEL")
	add(t, st, 32, "Tensei Shitara Slime Datta Ken 4th Season Part 3", "TV", 2027)
	sequel(t, st, 32, 31, "PREQUEL")
	add(t, st, 41, "Kusuriya no Hitorigoto 3rd Season", "TV", 2026)
	sequel(t, st, 41, 94, "PREQUEL")
	seasonFiles(t, st, 41, 0, 2)
	seasonFiles(t, st, 41, 3, 6)
	add(t, st, 42, "Kusuriya no Hitorigoto 3rd Season Part 2", "TV", 2027)
	sequel(t, st, 42, 41, "PREQUEL")
	add(t, st, 51, "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", "TV", 2024)
	sequel(t, st, 51, 93, "PREQUEL")
	add(t, st, 52, "Re:Zero kara Hajimeru Isekai Seikatsu 4th Season", "TV", 2026)
	sequel(t, st, 52, 51, "PREQUEL")
	add(t, st, 61, "Mushoku Tensei II: Isekai Ittara Honki Dasu", "TV", 2023)
	sequel(t, st, 61, 92, "PREQUEL")
	add(t, st, 62, "Mushoku Tensei II: Isekai Ittara Honki Dasu Part 2", "TV", 2024)
	sequel(t, st, 62, 61, "PREQUEL")
	add(t, st, 63, "Mushoku Tensei III: Isekai Ittara Honki Dasu", "TV", 2026)
	sequel(t, st, 63, 62, "PREQUEL")
	add(t, st, 64, "Mushoku Tensei III: Isekai Ittara Honki Dasu Part 2", "TV", 2027)
	sequel(t, st, 64, 63, "PREQUEL")
	add(t, st, 71, "Dorohedoro", "TV", 2020)
	add(t, st, 72, "Dorohedoro Season 2", "ONA", 2026)
	sequel(t, st, 72, 71, "PREQUEL")
	add(t, st, 81, "Yasei no Last Boss ga Arawareta! 2nd Season", "ONA", 2026)
	sequel(t, st, 81, 91, "PREQUEL")
	seasonFiles(t, st, 81, 0, 4)
	seasonFiles(t, st, 81, 2, 5)
	// Traps: no prequel, so a trailing number is part of the title.
	add(t, st, 82, "Mob Psycho 100", "TV", 2016)
	add(t, st, 83, "Kono Subarashii Sekai ni Shukufuku wo! 3", "TV", 2024)
	sequel(t, st, 83, 90, "PREQUEL")
	// The title marker wins over the files.
	add(t, st, 84, "Some Show Season 2", "TV", 2025)
	sequel(t, st, 84, 89, "PREQUEL")
	seasonFiles(t, st, 84, 3, 4)
	// A prequel outside the catalog and no signal: no auto mapping.
	add(t, st, 85, "Natsume Yuujinchou Shichi", "TV", 2024)
	sequel(t, st, 85, 99, "PREQUEL")
	// A continuation cour starts after the earlier cours of its season; a separate
	// season (51 -> 52) keeps offset 0 even with unknown episode counts.
	episodes(t, st, 31, 24)
	episodes(t, st, 41, 12)
	episodes(t, st, 61, 12)
	episodes(t, st, 63, 13)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id     int64
		title  string
		season int // -1: no mapping
		offset int
	}{
		{11, "Youjo Senki", 2, 0},
		{21, "Honzuki no Gekokujou Ryoushu no Youjo", 4, 0},
		{31, "Tensei Shitara Slime Datta Ken", 4, 0},
		{32, "Tensei Shitara Slime Datta Ken", 4, 24},
		{41, "Kusuriya no Hitorigoto", 3, 0},
		{42, "Kusuriya no Hitorigoto", 3, 12},
		{51, "ReZero kara Hajimeru Isekai Seikatsu", 3, 0},
		{52, "ReZero kara Hajimeru Isekai Seikatsu", 4, 0},
		{61, "Mushoku Tensei Isekai Ittara Honki Dasu", 2, 0},
		{62, "Mushoku Tensei Isekai Ittara Honki Dasu", 2, 12},
		{63, "Mushoku Tensei Isekai Ittara Honki Dasu", 3, 0},
		{64, "Mushoku Tensei Isekai Ittara Honki Dasu", 3, 13},
		{71, "Dorohedoro", 1, 0},
		{72, "Dorohedoro", 2, 0},
		{81, "Yasei no Last Boss ga Arawareta!", 2, 0},
		{82, "Mob Psycho 100", 1, 0},
		{83, "Kono Subarashii Sekai ni Shukufuku wo!", 3, 0},
		{84, "Some Show", 2, 0},
		{85, "", -1, 0},
	} {
		m := mapping(t, st, tc.id)
		got := -1
		if m.Season != nil && m.Source != store.ShowSourceNone {
			got = *m.Season
		}
		if got != tc.season || (tc.season >= 0 && (m.Title != tc.title || m.EpOffset != tc.offset)) {
			t.Errorf("series %d: got %q season %d offset %d, want %q season %d offset %d",
				tc.id, m.Title, got, m.EpOffset, tc.title, tc.season, tc.offset)
		}
	}
}
