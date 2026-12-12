// SPDX-License-Identifier: GPL-3.0-or-later
package layout

import (
	"context"
	"testing"
)

func TestDeriveFormats(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	add(t, st, 11, "Dorohedoro", "TV", 2020)
	add(t, st, 12, "Dorohedoro Season 2", "ONA", 2026)
	sequel(t, st, 12, 11, "PREQUEL")
	add(t, st, 21, "Tongari Boushi no Atelier", "ONA", 2026)
	add(t, st, 31, "Kaii", "TV_SHORT", 2024)
	add(t, st, 41, "Show", "TV", 2020)
	add(t, st, 42, "Show OVA", "OVA", 2021)
	sequel(t, st, 42, 41, "PREQUEL")
	add(t, st, 51, "Lone OVA", "OVA", 2019)
	add(t, st, 61, "Side OVA", "OVA", 2022)
	sequel(t, st, 61, 98, "PREQUEL") // 98 is not in the catalog
	add(t, st, 71, "Lone Special", "SPECIAL", 2023)
	add(t, st, 81, "Song", "MUSIC", 2023)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id     int64
		title  string
		season int // -1: no mapping
	}{
		{11, "Dorohedoro", 1},
		{12, "Dorohedoro", 2},
		{21, "Tongari Boushi no Atelier", 1},
		{31, "Kaii", 1},
		{41, "Show", 1},
		{42, "Show", 0},
		{51, "Lone OVA", 1},
		{61, "Side OVA", 0},
		{71, "Lone Special", 0},
		{81, "", -1},
	} {
		m := mapping(t, st, tc.id)
		got := -1
		if m.Season != nil {
			got = *m.Season
		}
		if m.Title != tc.title || got != tc.season {
			t.Errorf("series %d: got %q season %d, want %q season %d", tc.id, m.Title, got, tc.title, tc.season)
		}
	}
	if rel, ok, err := FolderFor(ctx, st, 21); err != nil || !ok || rel != "Tongari Boushi no Atelier (2026)/Season 01" {
		t.Errorf("FolderFor(21) = %q, %v, %v", rel, ok, err)
	}
}
