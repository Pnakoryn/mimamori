// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// mobEnv seeds Mob Psycho 100 and its season 2 (whose SEQUEL, 140439, is not in the catalog)
// and a season 3 file in the season 2 folder, which suggests the untracked 140439.
func mobEnv(t *testing.T, dryRun bool) *env {
	t.Helper()
	e := newEnv(t, dryRun)
	err := e.st.WithTx(context.Background(), func(tx *store.Tx) error {
		for _, s := range []struct {
			id    int64
			title string
			rel   []store.Relation
		}{
			{21507, "Mob Psycho 100", []store.Relation{{Namespace: "anilist", RelatedID: "101338", RelationType: "SEQUEL"}}},
			{101338, "Mob Psycho 100 II", []store.Relation{{Namespace: "anilist", RelatedID: "21507", RelationType: "PREQUEL"},
				{Namespace: "anilist", RelatedID: "140439", RelationType: "SEQUEL"}}},
		} {
			if err := putSeries(tx, s.id, s.title, s.rel); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(e.root, "Mob Psycho 100 II", "Mob Psycho 100 II - S03E01.mkv"))
	return e
}

func putSeries(tx *store.Tx, id int64, title string, rels []store.Relation) error {
	ctx := context.Background()
	if err := tx.UpsertSeries(ctx, store.Series{ID: id, TitleRomaji: title, Format: "TV", AiringStatus: "FINISHED",
		SeasonYear: ptr(2019), ListStatus: "CURRENT"}); err != nil {
		return err
	}
	if err := tx.ReplaceTitles(ctx, id, store.TitleMain, []store.SeriesTitle{{Title: title,
		Normalized: recognition.Normalize(title, recognition.LevelFull)}}); err != nil {
		return err
	}
	return tx.ReplaceRelations(ctx, id, rels)
}

// fakeAddLibrary stores the entry as Mob Psycho 100 III and records the calls.
func (e *env) fakeAddLibrary(calls *[]int64, failing ...int64) {
	e.orc.d.AddLibrary = func(ctx context.Context, id int64) (bool, string, error) {
		*calls = append(*calls, id)
		for _, f := range failing {
			if f == id {
				return false, "", errors.New("anilist down")
			}
		}
		title := "Mob Psycho 100 III"
		err := e.st.WithTx(ctx, func(tx *store.Tx) error {
			return putSeries(tx, id, title, []store.Relation{{Namespace: "anilist", RelatedID: "101338", RelationType: "PREQUEL"}})
		})
		return err == nil, title, err
	}
}

func stepSummary(res *Result, name string) string {
	for _, s := range res.Stats.Steps {
		if s.Name == name {
			return s.Summary
		}
	}
	return ""
}

func TestScanAddsLibraryEntryAndScansAgain(t *testing.T) {
	e := mobEnv(t, false)
	var calls []int64
	e.fakeAddLibrary(&calls)
	res := e.run(KindScan)
	if len(calls) != 1 || calls[0] != 140439 {
		t.Fatalf("AddLibrary calls = %v, want [140439]", calls)
	}
	if got := stepSummary(res, "scan"); !strings.Contains(got, "added 1 library-only series (Mob Psycho 100 III)") {
		t.Errorf("scan summary = %q", got)
	}
	files, err := e.st.ListLocalFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if filepath.Base(f.Path) == "Mob Psycho 100 II - S03E01.mkv" {
			if f.Status != store.FilePresent || f.SeriesID == nil || *f.SeriesID != 140439 {
				t.Errorf("file = %+v, want present for 140439", f)
			}
			return
		}
	}
	t.Error("file not recorded")
}

func TestScanDryRunOnlyReportsLibraryEntry(t *testing.T) {
	e := mobEnv(t, true)
	var calls []int64
	e.fakeAddLibrary(&calls)
	res := e.run(KindScan)
	if len(calls) != 0 {
		t.Errorf("AddLibrary called in a dry run: %v", calls)
	}
	if got := stepSummary(res, "scan"); !strings.Contains(got, "would add 1 library-only series") {
		t.Errorf("scan summary = %q", got)
	}
}

func TestLibraryCandidates(t *testing.T) {
	file := func(sugg int64, folder bool) store.LocalFile {
		f := store.LocalFile{Suggestion: &sugg}
		if folder {
			f.FolderSeriesID = ptr(int64(1))
		}
		return f
	}
	var fs []store.LocalFile
	for _, id := range []int64{9, 8, 7, 6, 5, 4, 3} {
		fs = append(fs, file(-id, true), file(-id, true))
	}
	fs = append(fs, file(-1, false), file(2, true))
	got := libraryCandidates(fs)
	if fmt.Sprint(got) != "[3 4 5 6 7]" {
		t.Errorf("libraryCandidates = %v, want the 5 lowest of 7 distinct; none outside a mapped folder or positive", got)
	}
}

func TestScanContinuesAfterAddLibraryError(t *testing.T) {
	e := mobEnv(t, false)
	var calls []int64
	e.fakeAddLibrary(&calls, 140439)
	if res := e.run(KindScan); res == nil || len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
}

// untrackedEnv seeds n series "Show Alpha".. each with an untracked SEQUEL (AniList 2000+i) and
// a season 2 file in its folder, so the scan suggests n entries outside the catalog.
func untrackedEnv(t *testing.T, n int) *env {
	t.Helper()
	e := newEnv(t, false)
	names := []string{"Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot", "Golf"}
	err := e.st.WithTx(context.Background(), func(tx *store.Tx) error {
		for i := range n {
			rel := []store.Relation{{Namespace: "anilist", RelatedID: fmt.Sprint(2000 + i), RelationType: "SEQUEL"}}
			if err := putSeries(tx, int64(1000+i), "Show "+names[i], rel); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		writeFile(t, filepath.Join(e.root, "Show "+names[i], fmt.Sprintf("Show %s - S02E01.mkv", names[i])))
	}
	return e
}

func TestScanAddsTheOthersWhenOneAddLibraryFails(t *testing.T) {
	e := untrackedEnv(t, 3)
	var calls []int64
	e.fakeAddLibrary(&calls, 2001)
	res := e.run(KindScan)
	if fmt.Sprint(calls) != "[2000 2001 2002]" {
		t.Fatalf("AddLibrary calls = %v, want all three tried", calls)
	}
	got := stepSummary(res, "scan")
	if !strings.Contains(got, "added 2 library-only series") {
		t.Errorf("scan summary = %q, want the two that worked", got)
	}
	for _, s := range res.Stats.Steps {
		if s.Name == "scan" && s.Status != StatusOK {
			t.Errorf("scan step = %+v, want ok", s)
		}
	}
	if res.Err != nil {
		t.Errorf("run error = %v", res.Err)
	}
}

func TestScanAddsAtMostFiveLibraryEntries(t *testing.T) {
	e := untrackedEnv(t, 7)
	var calls []int64
	e.fakeAddLibrary(&calls)
	res := e.run(KindScan)
	if len(calls) != maxLibraryAdds {
		t.Fatalf("AddLibrary calls = %v, want exactly %d", calls, maxLibraryAdds)
	}
	if got := stepSummary(res, "scan"); !strings.Contains(got, "added 5 library-only series") {
		t.Errorf("scan summary = %q", got)
	}
}

// The first scan's ledger transitions (the season 1 file) still count after the re-scan.
func TestScanCountsLedgerChangesOfBothScans(t *testing.T) {
	e := mobEnv(t, false)
	writeFile(t, filepath.Join(e.root, "Mob Psycho 100", "Mob Psycho 100 - 01.mkv"))
	var calls []int64
	e.fakeAddLibrary(&calls)
	res := e.run(KindScan)
	if len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
	if res.Stats.LedgerChanges < 2 {
		t.Errorf("LedgerChanges = %d, want the first scan's (season 1 file) plus the re-scan's", res.Stats.LedgerChanges)
	}
}
