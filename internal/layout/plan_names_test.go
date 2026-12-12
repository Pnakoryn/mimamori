// SPDX-License-Identifier: GPL-3.0-or-later
package layout

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestPlanOneNameStyle(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	root := t.TempDir()
	add(t, st, 11, "Yomi no Tsugai", "TV", 2026)
	if _, err := Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	file := func(p string, ep float64, res string) {
		id := int64(11)
		f := store.LocalFile{Path: p, SeriesID: &id, Group: "SubsPlease", Resolution: res, Status: store.FilePresent,
			EpFrom: fp(ep), EpTo: fp(ep)}
		if err := st.UpsertLocalFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	const batch = "Yomi no Tsugai/[SubsPlease] Yomi no Tsugai (01-24) (720p) [Batch]/"
	const s1 = "Yomi no Tsugai (2026)/Season 01/"
	file(batch+"[SubsPlease] Yomi no Tsugai - 01v2 (720p) [E50C75A1].mkv", 1, "720p")
	file("Yomi no Tsugai/[SubsPlease] Yomi no Tsugai - 01 (1080p) [AAAAAAAA].mkv", 1, "1080p")
	file("Yomi no Tsugai/[SubsPlease] Yomi no Tsugai - 02 (1080p) [BBBBBBBB].mkv", 2, "1080p")
	file("Yomi no Tsugai/z/[SubsPlease] Yomi no Tsugai - 02 (1080p) [CCCCCCCC].mkv", 2, "1080p")
	file(s1+"Yomi no Tsugai - S01E03 - [SubsPlease][1080p].mkv", 3, "1080p") // an old version name
	file(s1+"Yomi no Tsugai - S01E04 [SubsPlease][1080p].mkv", 4, "1080p")   // already in place

	got, err := Plan(ctx, st, root, []int64{11})
	if err != nil {
		t.Fatal(err)
	}
	want := []Move{
		{SeriesID: 11, From: batch + "[SubsPlease] Yomi no Tsugai - 01v2 (720p) [E50C75A1].mkv", To: s1 + "Yomi no Tsugai - S01E01 [SubsPlease][720p].mkv"},
		{SeriesID: 11, From: "Yomi no Tsugai/[SubsPlease] Yomi no Tsugai - 01 (1080p) [AAAAAAAA].mkv", To: s1 + "Yomi no Tsugai - S01E01 [SubsPlease][1080p].mkv"},
		{SeriesID: 11, From: "Yomi no Tsugai/[SubsPlease] Yomi no Tsugai - 02 (1080p) [BBBBBBBB].mkv", To: s1 + "Yomi no Tsugai - S01E02 [SubsPlease][1080p].mkv"},
		{SeriesID: 11, From: "Yomi no Tsugai/z/[SubsPlease] Yomi no Tsugai - 02 (1080p) [CCCCCCCC].mkv", To: s1 + "Yomi no Tsugai - S01E02 [SubsPlease][1080p].mkv",
			Reason: "conflict: Yomi no Tsugai - S01E02 [SubsPlease][1080p].mkv exists"},
		{SeriesID: 11, From: s1 + "Yomi no Tsugai - S01E03 - [SubsPlease][1080p].mkv", To: s1 + "Yomi no Tsugai - S01E03 [SubsPlease][1080p].mkv"},
	}
	byFrom := func(a, b Move) int { return cmp.Compare(a.From, b.From) }
	slices.SortFunc(got, byFrom)
	slices.SortFunc(want, byFrom)
	if !slices.Equal(got, want) {
		t.Errorf("Plan:\n got %+v\nwant %+v", got, want)
	}
	for _, m := range got {
		if strings.Contains(m.To, " - [") {
			t.Errorf("version-style name %q", m.To)
		}
	}
}
