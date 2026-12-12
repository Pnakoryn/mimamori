// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	mob1, mob2 = int64(21507), int64(101338) // Mob Psycho 100 and its season 2
	showDir    = "Mobu Show (2016)"          // a show title the catalog does not know
)

func showFile(season, ep int) string {
	return fmt.Sprintf("%s/Season %02d/Mob Psycho 100 - S%02dE%02d [Group][1080p].mkv", showDir, season, season, ep)
}

// showRoot is a show folder with episodes 1..n of Season 01 (locked to Mob Psycho 100) and
// of Season 02 (no lock; season 2's show mapping names the show), plus the extra season
// folders, scanned once.
func showRoot(t *testing.T, n int, extra ...string) (string, *store.Store, *Scanner, *Report) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	for i := 1; i <= n; i++ {
		touch(t, root, showFile(1, i), "")
		touch(t, root, showFile(2, i), "")
	}
	for _, d := range extra {
		if err := os.MkdirAll(filepath.Join(root, showDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		touch(t, root, showDir+"/"+d+"/01.mkv", "")
	}
	st, sc := newFixture(t, root)
	if err := MapFolder(ctx, st, root, mob1, showDir+"/Season 01"); err != nil {
		t.Fatal(err)
	}
	two := 2
	if err := st.SetShowMapping(ctx, mob2, store.ShowMapping{Title: "Mobu Show", Season: &two, Source: store.ShowSourceAuto}); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	return root, st, sc, rep
}

func folderOf(rep *Report, p string) (store.LibraryFolder, bool) {
	for _, f := range rep.Folders {
		if f.Path == p {
			return f, true
		}
	}
	return store.LibraryFolder{}, false
}

func TestShowFolderSeasons(t *testing.T) {
	_, _, _, rep := showRoot(t, 3, "Season 03")
	for p, want := range map[string]int64{showDir + "/Season 01": mob1, showDir + "/Season 02": mob2} {
		f, ok := folderOf(rep, p)
		if !ok || f.SeriesID == nil || *f.SeriesID != want {
			t.Errorf("%s: %+v, want series %d", p, f, want)
		}
	}
	inv := BuildInventory(rep.Files)
	if got := FormatRanges(inv[mob1]); got != "1-3" {
		t.Errorf("season 1 episodes %q", got)
	}
	if got := FormatRanges(inv[mob2]); got != "1-3" {
		t.Errorf("season 2 episodes %q", got)
	}
	// No series has a season 3 of this show: unmapped, listed with its two-segment path.
	f, ok := folderOf(rep, showDir+"/Season 03")
	if !ok || f.SeriesID != nil || f.Method != store.FolderNone {
		t.Errorf("Season 03: %+v (found %v), want unmapped", f, ok)
	}
	if lf, ok := fileByPath(rep, showDir+"/Season 03/01.mkv"); !ok || lf.Status != store.FileUnknown {
		t.Errorf("Season 03 file: %+v", lf)
	}
}

func TestShowFolderSeasonIdentifiedByName(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	touch(t, root, "Bocchi the Rock! (2022)/Season 01/Bocchi the Rock! - S01E01 [Group][1080p].mkv", "")
	touch(t, root, "Bocchi the Rock! (2022)/Season 03/Bocchi the Rock! - S03E01 [Group][1080p].mkv", "")
	st, sc := newFixture(t, root)
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := folderOf(rep, "Bocchi the Rock! (2022)/Season 01"); !ok || f.SeriesID == nil || *f.SeriesID != bocchi {
		t.Errorf("Season 01: %+v", f)
	}
	if f, ok := folderOf(rep, "Bocchi the Rock! (2022)/Season 03"); !ok || f.SeriesID != nil {
		t.Errorf("Season 03: %+v (found %v), want unmapped", f, ok)
	}
	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range folders {
		found = found || (f.Path == "Bocchi the Rock! (2022)/Season 03" && f.SeriesID == nil && f.Method == store.FolderNone)
	}
	if !found {
		t.Errorf("unmapped Season 03 not stored: %+v", folders)
	}
}

func TestShowFolderSeasonMassRemoval(t *testing.T) {
	ctx := context.Background()
	root, _, sc, _ := showRoot(t, 6)
	for i := 1; i <= 6; i++ {
		remove(t, root, showFile(2, i))
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 0 || rep.Held != 6 || len(rep.Problems) != 1 || rep.Problems[0].Kind != ProblemMass ||
		rep.Problems[0].SeriesID != mob2 {
		t.Fatalf("removed %d held %d problems %+v", rep.Removed, rep.Held, rep.Problems)
	}
	if got := FormatRanges(BuildInventory(rep.Files)[mob1]); got != "1-6" {
		t.Errorf("season 1 episodes %q", got)
	}
}

func TestShowFolderTopFilesAreSeasonOne(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	touch(t, root, showDir+"/01.mkv", "")
	touch(t, root, showFile(2, 1), "")
	st, sc := newFixture(t, root)
	one := 1
	if err := st.SetShowMapping(ctx, mob1, store.ShowMapping{Title: "Mobu Show", Season: &one, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := folderOf(rep, showDir); !ok || f.SeriesID == nil || *f.SeriesID != mob1 {
		t.Errorf("show folder: %+v", f)
	}
	if lf, ok := fileByPath(rep, showDir+"/01.mkv"); !ok || lf.SeriesID == nil || *lf.SeriesID != mob1 || lf.Status != store.FilePresent {
		t.Errorf("file in the show folder: %+v", lf)
	}
	// Without a show mapping of its own, Season 02 is season 2 of the show folder's series.
	if f, ok := folderOf(rep, showDir+"/Season 02"); !ok || f.SeriesID == nil || *f.SeriesID != mob2 {
		t.Errorf("Season 02: %+v", f)
	}
}

// TestShowMappingKeepsFlatClaims: the show mappings a sync derives (whatever the layout
// setting) leave the flat layout's claims alone: a top-level folder with a "Season 2"
// folder stays its season 1's folder.
func TestShowMappingKeepsFlatClaims(t *testing.T) {
	ctx := context.Background()
	root := copyLayout(t, "seasons")
	st, sc := newFixture(t, root)
	if n, err := layout.Derive(ctx, st); err != nil || n == 0 {
		t.Fatalf("Derive: %d, %v", n, err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := folderOf(rep, "Vinland Saga"); !ok || f.SeriesID == nil || *f.SeriesID != 101348 {
		t.Errorf("Vinland Saga: %+v", f)
	}
	want := map[int64]string{21507: "Mob Psycho 100", 101338: "Mob Psycho 100/Season 2", 101348: "Vinland Saga"}
	for id, p := range want {
		s, err := st.GetSeries(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if s.FolderPath == nil || *s.FolderPath != p {
			t.Errorf("series %d folder = %v, want %q", id, s.FolderPath, p)
		}
	}
}

// TestShowSeasonOffsetSubtracted: a file in a Season NN folder is named S{n}E{episode+offset}
// by layout.Plan, so a full scan stores the series' own episode number.
func TestShowSeasonOffsetSubtracted(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	touch(t, root, showFile(2, 13), "")
	st, sc := newFixture(t, root)
	two := 2
	if err := st.SetShowMapping(ctx, mob2, store.ShowMapping{Title: "Mobu Show", Season: &two, EpOffset: 12, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rep, err := sc.Scan(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		lf, ok := fileByPath(rep, showFile(2, 13))
		if !ok || lf.SeriesID == nil || *lf.SeriesID != mob2 || lf.EpFrom == nil || *lf.EpFrom != 1 || *lf.EpTo != 1 {
			t.Fatalf("file: %+v", lf)
		}
	}
	moves, err := layout.Plan(ctx, st, root, []int64{mob2})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range moves {
		// Folder and title may change; the episode must stay S02E13 (not S02E25).
		if !strings.Contains(m.To, "S02E13") {
			t.Errorf("episode renamed after a full scan: %+v", m)
		}
	}
}

// TestShowSeasonOffsetKeepsOwnNumbering: a release name in the series' own numbering, saved
// unrenamed into the Season NN folder, keeps its episode number (no zero or negative episode).
func TestShowSeasonOffsetKeepsOwnNumbering(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	own := showDir + "/Season 02/[SubsPlease] Mob Psycho 100 S2 - 01 (1080p).mkv"
	touch(t, root, own, "")
	touch(t, root, showFile(2, 3), "")
	st, sc := newFixture(t, root)
	two := 2
	if err := st.SetShowMapping(ctx, mob2, store.ShowMapping{Title: "Mobu Show", Season: &two, EpOffset: 12, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]float64{own: 1, showFile(2, 3): 3} {
		lf, ok := fileByPath(rep, p)
		if !ok || lf.SeriesID == nil || *lf.SeriesID != mob2 || lf.EpFrom == nil || *lf.EpFrom != want || *lf.EpTo != want {
			t.Errorf("%s: want episode %v, got %+v", p, want, lf)
		}
	}
}

// TestShowSeasonOffsetRoundTrip: Plan, Apply, a full scan and Plan again over several
// episodes of an offset season returns no moves, and every file keeps its series and episode.
// Apply locks the series to its season folder, and episodes 2+ in layout numbering (S02E14,
// S02E15) lie past the series' length, so this covers the locked path and the shift before
// recognition.
func TestShowSeasonOffsetRoundTrip(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for ep := 1; ep <= 3; ep++ {
		touch(t, root, showFile(2, ep), "")
	}
	st, sc := newFixture(t, root)
	two := 2
	if err := st.SetShowMapping(ctx, mob2, store.ShowMapping{Title: "Mobu Show", Season: &two, EpOffset: 12, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Scan(ctx, true); err != nil {
		t.Fatal(err)
	}
	moves, err := layout.Plan(ctx, st, root, []int64{mob2})
	if err != nil {
		t.Fatal(err)
	}
	done, skipped, err := layout.Apply(ctx, st, nil, root, moves, time.Now())
	if err != nil || done != 3 || len(skipped) != 0 {
		t.Fatalf("Apply: done %d, skipped %+v, err %v (moves %+v)", done, skipped, err, moves)
	}
	rep, err := sc.Scan(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[float64]bool{}
	for _, lf := range rep.Files {
		if lf.SeriesID == nil || *lf.SeriesID != mob2 || lf.EpFrom == nil {
			t.Errorf("file not in series %d: %+v", mob2, lf)
			continue
		}
		got[*lf.EpFrom] = true
	}
	for ep := 1.0; ep <= 3; ep++ {
		if !got[ep] {
			t.Errorf("episode %v missing after the full scan: %v", ep, got)
		}
	}
	again, err := layout.Plan(ctx, st, root, []int64{mob2})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range again {
		if m.Reason == "" {
			t.Errorf("Plan after Apply and a full scan moves %+v", m)
		}
	}
}

// episodeOf scans root (full or not) and returns the series and first episode of the file p.
func episodeOf(t *testing.T, sc *Scanner, full bool, p string) (int64, float64) {
	t.Helper()
	rep, err := sc.Scan(context.Background(), full)
	if err != nil {
		t.Fatal(err)
	}
	lf, ok := fileByPath(rep, p)
	if !ok || lf.SeriesID == nil || lf.EpFrom == nil {
		t.Fatalf("%s not placed: %+v", p, lf)
	}
	return *lf.SeriesID, *lf.EpFrom
}

// TestShowSeasonZeroOffset: in a "Season 00" folder with an episode offset, only a
// name carrying S00 is in layout numbering; a release name's bare "- 05" states no season
// and keeps its number.
func TestShowSeasonZeroOffset(t *testing.T) {
	const kobatoSP = int64(10098) // Kobato. Special, 8 episodes
	ctx := context.Background()
	root := t.TempDir()
	dir := "Kobato Show (2009)/Season 00/"
	bare, layoutName := dir+"[Group] Kobato. - 05 [1080p].mkv", dir+"Kobato Show - S00E05 [Group][1080p].mkv"
	touch(t, root, bare, "")
	touch(t, root, layoutName, "")
	st, sc := newFixture(t, root)
	zero := 0
	if err := st.SetShowMapping(ctx, kobatoSP, store.ShowMapping{Title: "Kobato Show", Season: &zero, EpOffset: 2, Source: store.ShowSourceManual}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]float64{bare: 5, layoutName: 3} {
		if id, ep := episodeOf(t, sc, true, p); id != kobatoSP || ep != want {
			t.Errorf("%s: series %d episode %v, want %d episode %v", p, id, ep, kobatoSP, want)
		}
	}
}

// TestShowOffsetEditRescans: a cached placement was made under the old show mapping;
// after the offset is edited, a normal scan gives the files at layout names the new numbers.
func TestShowOffsetEditRescans(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	touch(t, root, showFile(2, 13), "")
	st, sc := newFixture(t, root)
	two := 2
	setOffset := func(off int) {
		t.Helper()
		if err := st.SetShowMapping(ctx, mob2, store.ShowMapping{Title: "Mobu Show", Season: &two, EpOffset: off, Source: store.ShowSourceManual}); err != nil {
			t.Fatal(err)
		}
	}
	setOffset(12)
	if id, ep := episodeOf(t, sc, false, showFile(2, 13)); id != mob2 || ep != 1 {
		t.Fatalf("offset 12: series %d episode %v, want %d episode 1", id, ep, mob2)
	}
	setOffset(10)
	if id, ep := episodeOf(t, sc, false, showFile(2, 13)); id != mob2 || ep != 3 {
		t.Errorf("offset 10, normal scan: series %d episode %v, want %d episode 3", id, ep, mob2)
	}
}
