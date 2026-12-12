// SPDX-License-Identifier: GPL-3.0-or-later

package layout

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func fp(f float64) *float64 { return &f }

// localFile records a present file of the series at p with episode ep (0: none).
func localFile(t *testing.T, st *store.Store, id int64, p string, ep float64, group string) {
	t.Helper()
	f := store.LocalFile{Path: p, SeriesID: &id, Group: group, Resolution: "1080p", Status: store.FilePresent}
	if ep > 0 {
		f.EpFrom, f.EpTo = fp(ep), fp(ep)
	}
	if err := st.UpsertLocalFile(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

func TestPlan(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	root := t.TempDir()
	add(t, st, 11, "Show: One", "TV", 2020)
	add(t, st, 12, "Show Two", "TV", 2022)
	add(t, st, 14, "Show Movie", "MOVIE", 2023)
	add(t, st, 15, "Lonely", "TV", 2019)
	add(t, st, 16, "Unmapped", "TV", 2018)
	sequel(t, st, 11, 12, "SEQUEL")
	sequel(t, st, 12, 14, "SEQUEL")
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	// Season 2 is a split cour numbered on from season 1: episode 1 is S02E13.
	if err := st.SetShowMapping(ctx, 12, store.ShowMapping{Title: "Show One", Season: ip(2), EpOffset: 12, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetShowMapping(ctx, 16, store.ShowMapping{}); err != nil {
		t.Fatal(err)
	}

	localFile(t, st, 11, "Show One/[A] Show One - 01 [1080p].mkv", 1, "A")
	localFile(t, st, 11, "Show One/[A] Show One - 02 [1080p].mkv", 2, "A")
	localFile(t, st, 11, "Show One/[B] Show One - 02 [1080p].MKV", 2, "B") // a second version
	localFile(t, st, 11, "Show One (2020)/Season 01/Show One - S01E03 [A][1080p].mkv", 3, "A")
	localFile(t, st, 11, "Show One/[A] Show One - 04 [1080p].mkv", 4, "A") // its name is taken
	localFile(t, st, 11, "Show One/Show One - Recap.mkv", 0, "")
	localFile(t, st, 12, "Show Two/[A] Show Two - 01 [1080p].mkv", 1, "A")
	localFile(t, st, 14, "Movie/[A] Show Movie [1080p].mkv", 0, "A")
	localFile(t, st, 15, "Lonely/[C] Lonely - 01 [1080p].mkv", 1, "C")
	localFile(t, st, 16, "Unmapped/[C] Unmapped - 01 [1080p].mkv", 1, "C")
	// Another file sits at episode 4's name.
	taken := filepath.Join(root, "Show One (2020)", "Season 01", "Show One - S01E04 [A][1080p].mkv")
	if err := os.MkdirAll(filepath.Dir(taken), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(taken, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := Plan(ctx, st, root, []int64{11, 12, 14, 15, 16})
	if err != nil {
		t.Fatal(err)
	}
	s1 := "Show One (2020)/Season 01/"
	want := []Move{
		{SeriesID: 11, From: "Show One/Show One - Recap.mkv", Reason: ReasonNoEpisode},
		{SeriesID: 11, From: "Show One/[A] Show One - 01 [1080p].mkv", To: s1 + "Show One - S01E01 [A][1080p].mkv"},
		{SeriesID: 11, From: "Show One/[A] Show One - 02 [1080p].mkv", To: s1 + "Show One - S01E02 [A][1080p].mkv"},
		{SeriesID: 11, From: "Show One/[B] Show One - 02 [1080p].MKV", To: s1 + "Show One - S01E02 [B][1080p].mkv"},
		{SeriesID: 11, From: "Show One/[A] Show One - 04 [1080p].mkv", To: s1 + "Show One - S01E04 [A][1080p].mkv",
			Reason: "conflict: Show One - S01E04 [A][1080p].mkv exists"},
		{SeriesID: 12, From: "Show Two/[A] Show Two - 01 [1080p].mkv", To: "Show One (2020)/Season 02/Show One - S02E13 [A][1080p].mkv"},
		{SeriesID: 14, From: "Movie/[A] Show Movie [1080p].mkv", To: "Show Movie (2023)/Show Movie (2023) [A][1080p].mkv"},
		{SeriesID: 15, From: "Lonely/[C] Lonely - 01 [1080p].mkv", To: "Lonely (2019)/Season 01/Lonely - S01E01 [C][1080p].mkv"},
		{SeriesID: 16, From: "Unmapped/[C] Unmapped - 01 [1080p].mkv", Reason: ReasonNoMapping},
	}
	sortMoves := func(ms []Move) {
		slices.SortFunc(ms, func(a, b Move) int {
			return cmp.Or(cmp.Compare(a.SeriesID, b.SeriesID), strings.Compare(a.From, b.From))
		})
	}
	sortMoves(got)
	sortMoves(want)
	if !slices.Equal(got, want) {
		t.Errorf("Plan:\n got %+v\nwant %+v", got, want)
	}
}
