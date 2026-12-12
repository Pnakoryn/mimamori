// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Kaguya-sama season 1 ("Love is War") and season 2 ("Love is War?") tie on the folder
// name "Kaguya-sama Love is War".
const (
	kaguya1 int64 = 101921
	kaguya2 int64 = 112641
	kaguyaF       = "Kaguya-sama Love is War"
)

func folderRow(rep *Report, p string) (store.LibraryFolder, bool) {
	for _, f := range rep.Folders {
		if f.Path == p {
			return f, true
		}
	}
	return store.LibraryFolder{}, false
}

func touchEpisodes(t *testing.T, root, dir, pattern string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		touch(t, root, dir+"/"+fmt.Sprintf(pattern, i), "")
	}
}

func TestTiedFolderSettled(t *testing.T) {
	cases := []struct {
		name    string
		files   string // file name pattern inside the tied folder
		sibling string // another top-level folder with bare numbered files
		want    int64
	}{
		{"stated season", "[Group] Kaguya-sama Love is War S2 - %02d.mkv", "", kaguya2},
		{"the other folder", "%02d.mkv", kaguyaF + " Season 2", kaguya1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			touchEpisodes(t, root, kaguyaF, tc.files, 12)
			if tc.sibling != "" {
				touchEpisodes(t, root, tc.sibling, "%02d.mkv", 12)
			}
			st, sc := newFixture(t, root)
			rep, err := sc.Scan(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			f, _ := folderRow(rep, kaguyaF)
			if f.SeriesID == nil || *f.SeriesID != tc.want || f.Method != store.FolderAuto {
				t.Fatalf("folder = %+v, want auto-mapped to %d", f, tc.want)
			}
			if len(f.Candidates) != 0 {
				t.Errorf("a settled folder keeps candidates %v", f.Candidates)
			}
			inv, err := LoadInventory(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			if got := FormatRanges(inv[tc.want]); got != "1-12" {
				t.Errorf("inventory of %d = %q, want 1-12", tc.want, got)
			}
			if len(rep.Attention) != 0 {
				t.Errorf("attention %v, want none", rep.Attention)
			}
			sr, err := st.GetSeries(ctx, tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if sr.FolderPath == nil || *sr.FolderPath != kaguyaF {
				t.Errorf("folder_path = %v, want %q", sr.FolderPath, kaguyaF)
			}
		})
	}
}

func TestTiedFolderNeedsAttention(t *testing.T) {
	for name, files := range map[string]string{
		"bare numbers": "%02d.mkv",
		// Without the "?" the names could be either season: Windows file names cannot hold one.
		"franchise name": "[Judas] Kaguya-sama wa Kokurasetai - %02d.mkv",
	} {
		t.Run(name, func(t *testing.T) { testTiedFolderNeedsAttention(t, files) })
	}
}

func testTiedFolderNeedsAttention(t *testing.T, files string) {
	ctx := context.Background()
	root := t.TempDir()
	touchEpisodes(t, root, kaguyaF, files, 12)
	st, sc := newFixture(t, root)
	for _, full := range []bool{false, false, true} { // the second scan keeps unchanged rows
		rep, err := sc.Scan(ctx, full)
		if err != nil {
			t.Fatal(err)
		}
		f, _ := folderRow(rep, kaguyaF)
		if f.SeriesID != nil || !slices.Equal(f.Candidates, []int64{kaguya1, kaguya2}) {
			t.Fatalf("folder = %+v, want unmapped with candidates %d and %d", f, kaguya1, kaguya2)
		}
		if len(rep.Unknown()) != 12 {
			t.Errorf("%d unknown files, want 12", len(rep.Unknown()))
		}
		for _, id := range []int64{kaguya1, kaguya2} {
			if r := rep.Attention[id]; len(r) != 1 || !strings.Contains(r[0], "12 unplaced files in \""+kaguyaF+"\"") {
				t.Errorf("attention of %d = %q", id, r)
			}
		}
		if len(rep.Attention) != 2 {
			t.Errorf("attention %v, want the two seasons", rep.Attention)
		}
	}
	stored, err := LoadAttention(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Errorf("stored attention %v, want the two seasons", stored)
	}

	// Mapping the folder by hand settles it.
	if err := MapFolder(ctx, st, sc.root, kaguya2, kaguyaF); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Attention) != 0 || len(rep.Unknown()) != 0 {
		t.Errorf("after mapping: attention %v, %d unknown files", rep.Attention, len(rep.Unknown()))
	}
	inv, err := LoadInventory(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatRanges(inv[kaguya2]); got != "1-12" {
		t.Errorf("inventory of season 2 = %q, want 1-12", got)
	}
}

func TestFindAttention(t *testing.T) {
	id := func(v int64) *int64 { return &v }
	folders := []store.LibraryFolder{
		{Path: "Mapped", SeriesID: id(1), Method: store.FolderAuto},
		{Path: "Tied", Method: store.FolderNone, Suggestion: id(2), Confidence: 0.7, Candidates: []int64{2, 3}},
		{Path: "Guess", Method: store.FolderNone, Suggestion: id(4), Confidence: 0.75},
		{Path: "Weak", Method: store.FolderNone, Suggestion: id(5), Confidence: 0.6},
		{Path: "Mapped/Season 4", Method: store.FolderNone, Suggestion: id(1), Confidence: 0.55},
	}
	unknown := func(p string, sugg *int64, conf float64) store.LocalFile {
		return store.LocalFile{Path: p, Status: store.FileUnknown, Suggestion: sugg, Confidence: conf}
	}
	files := []store.LocalFile{
		unknown("Tied/01.mkv", nil, 0),
		unknown("Tied/sub/02.mkv", nil, 0),
		unknown("Guess/01.mkv", nil, 0),
		unknown("Weak/01.mkv", nil, 0),
		unknown("Mapped/Season 4/01.mkv", id(1), 0.6),
		unknown("loose - 01.mkv", id(6), 0.72),
		unknown("fuzzy - 01.mkv", id(7), 0.5),
		{Path: "Mapped/03.mkv", Status: store.FileUnknown, FolderSeriesID: id(1), Suggestion: id(8), Confidence: 0.9},
		{Path: "Tied/03.mkv", Status: store.FilePresent, SeriesID: id(2)},
	}
	got := FindAttention(folders, files)
	want := map[int64]string{
		2: `2 unplaced files in "Tied" may be episodes of this series (the folder name fits AniList 3 as well)`,
		3: `2 unplaced files in "Tied" may be episodes of this series (the folder name fits AniList 2 as well)`,
		4: `1 unplaced file in "Guess"`,
		6: `1 unplaced file in "loose - 01.mkv"`,
	}
	for id, sub := range want {
		if r := got[id]; len(r) != 1 || !strings.Contains(r[0], sub) {
			t.Errorf("attention of %d = %q, want %q", id, r, sub)
		}
	}
	for id, r := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("series %d needs attention (%q), want not", id, r)
		}
	}
}
