// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const bocchi = int64(130003)

func bocchiFile(n int) string {
	return fmt.Sprintf("Bocchi the Rock!/[SubsPlease] Bocchi the Rock! - %02d (1080p).mkv", n)
}

// bocchiRoot is a library with episodes 1..n of Bocchi, scanned once.
func bocchiRoot(t *testing.T, n int) (string, *store.Store, *Scanner) {
	t.Helper()
	root := t.TempDir()
	for i := 1; i <= n; i++ {
		touch(t, root, bocchiFile(i), "")
	}
	st, sc := newFixture(t, root)
	if _, err := sc.Scan(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	return root, st, sc
}

func episodeStates(t *testing.T, st *store.Store) map[int]store.EpisodeRecord {
	t.Helper()
	recs, err := ledger.Load(context.Background(), st, bocchi)
	if err != nil {
		t.Fatal(err)
	}
	return recs[bocchi]
}

func remove(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, r := range rels {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(r))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeletedFileIsRemovedByUser(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	remove(t, root, bocchiFile(3))
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 1 || rep.Held != 0 || len(rep.Problems) != 0 {
		t.Errorf("removed %d held %d problems %v", rep.Removed, rep.Held, rep.Problems)
	}
	recs := episodeStates(t, st)
	r := recs[3]
	if r.State != ledger.AcquiredRemoved || r.Reason != ledger.ReasonRemovedByUser || r.LocalPath != bocchiFile(3) {
		t.Errorf("episode 3: %+v", r)
	}
	for _, ep := range []int{1, 2, 4, 5, 6} {
		if recs[ep].State != ledger.OnDisk {
			t.Errorf("episode %d is %s", ep, recs[ep].State)
		}
	}
	if ps, _ := LoadProblems(ctx, st); len(ps) != 0 {
		t.Errorf("problems %v", ps)
	}
}

func TestUnmountedRootMarksNothing(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	moved := t.TempDir()
	if err := os.Rename(filepath.Join(root, "Bocchi the Rock!"), filepath.Join(moved, "b")); err != nil {
		t.Fatal(err)
	}
	for _, scan := range []func() error{
		func() error { _, err := sc.Scan(ctx, false); return err },
		func() error { _, err := sc.ScanSeries(ctx, bocchi, false); return err },
	} {
		err := scan()
		if err == nil || !strings.Contains(err.Error(), "is empty but 6 files are on record") {
			t.Fatalf("empty root: %v", err)
		}
		for ep, r := range episodeStates(t, st) {
			if r.State != ledger.OnDisk {
				t.Errorf("episode %d is %s", ep, r.State)
			}
		}
	}
	ps, err := LoadProblems(ctx, st)
	if err != nil || len(ps) != 1 || ps[0].Kind != ProblemRoot || ps[0].SeriesID != 0 {
		t.Fatalf("problems %v, %v", ps, err)
	}
	// The share comes back: the problem clears.
	if err := os.Rename(filepath.Join(moved, "b"), filepath.Join(root, "Bocchi the Rock!")); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if ps, _ := LoadProblems(ctx, st); len(ps) != 0 {
		t.Errorf("problems after remount: %v", ps)
	}
}

func TestUnreadableRootMarksNothing(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Scan(ctx, false); err == nil {
		t.Fatal("a missing root must fail the scan")
	}
	if _, err := sc.ScanSeries(ctx, bocchi, false); err == nil {
		t.Fatal("a missing root must fail the series scan")
	}
	for ep, r := range episodeStates(t, st) {
		if r.State != ledger.OnDisk {
			t.Errorf("episode %d is %s", ep, r.State)
		}
	}
}

func TestMassDisappearanceIsHeld(t *testing.T) {
	ctx := context.Background()
	root, _, sc := bocchiRoot(t, 8)
	// Half is allowed (more than 50% is the limit); five of eight is not.
	remove(t, root, bocchiFile(1), bocchiFile(2), bocchiFile(3), bocchiFile(4))
	rep, err := sc.Scan(ctx, false)
	if err != nil || rep.Removed != 4 || rep.Held != 0 {
		t.Fatalf("4 of 8: removed %d held %d, %v", rep.Removed, rep.Held, err)
	}
	root, st, sc := bocchiRoot(t, 8)
	remove(t, root, bocchiFile(1), bocchiFile(2), bocchiFile(3), bocchiFile(4), bocchiFile(5))
	rep, err = sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 0 || rep.Held != 5 || len(rep.Problems) != 1 || rep.Problems[0].Kind != ProblemMass ||
		rep.Problems[0].SeriesID != bocchi {
		t.Fatalf("removed %d held %d problems %+v", rep.Removed, rep.Held, rep.Problems)
	}
	for ep, r := range episodeStates(t, st) {
		if r.State != ledger.OnDisk {
			t.Errorf("episode %d is %s", ep, r.State)
		}
	}
	if ps, _ := LoadProblems(ctx, st); len(ps) != 1 {
		t.Errorf("stored problems %v", ps)
	}
	// Still held on the next scan; ScanSeries holds them too.
	if rep, _ = sc.ScanSeries(ctx, bocchi, false); rep.Held != 5 || rep.Removed != 0 {
		t.Errorf("series scan: held %d removed %d", rep.Held, rep.Removed)
	}
	// The files come back: the problem goes away.
	for i := 1; i <= 5; i++ {
		touch(t, root, bocchiFile(i), "")
	}
	if rep, err = sc.Scan(ctx, false); err != nil || rep.Held != 0 || len(rep.Problems) != 0 {
		t.Fatalf("after restore: %+v, %v", rep, err)
	}
	if ps, _ := LoadProblems(ctx, st); len(ps) != 0 {
		t.Errorf("problems after restore: %v", ps)
	}
}

func TestConfirmedMassRemoval(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	var all []string
	for i := 1; i <= 6; i++ {
		all = append(all, bocchiFile(i))
	}
	remove(t, root, all...)
	if err := os.MkdirAll(filepath.Join(root, "Bocchi the Rock!"), 0o755); err != nil {
		t.Fatal(err)
	}
	touch(t, root, "Other/keep.txt", "") // the root is not empty
	rep, err := sc.Scan(ctx, false)
	if err != nil || rep.Held != 6 {
		t.Fatalf("held %d, %v", rep.Held, err)
	}
	if err := ConfirmRemoval(ctx, st, bocchi); err != nil {
		t.Fatal(err)
	}
	rep, err = sc.Scan(ctx, false)
	if err != nil || rep.Held != 0 || rep.Removed != 6 || len(rep.Problems) != 0 {
		t.Fatalf("confirmed: %+v, %v", rep, err)
	}
	for ep, r := range episodeStates(t, st) {
		if r.State != ledger.AcquiredRemoved || r.Reason != ledger.ReasonRemovedByUser {
			t.Errorf("episode %d: %+v", ep, r)
		}
	}
}

func TestLibraryWideDisappearanceIsHeld(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	// Two series of 6 files; two of Bocchi and five of Laid-Back Camp vanish: neither
	// series' own limit is exceeded by Bocchi, but 7 of 12 files across the library is.
	for i := 1; i <= 6; i++ {
		touch(t, root, bocchiFile(i), "")
		touch(t, root, fmt.Sprintf("Laid-Back Camp/%02d.mkv", i), "")
	}
	st, sc := newFixture(t, root)
	sc.minLibrary = 10
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	remove(t, root, bocchiFile(1), bocchiFile(2))
	for i := 1; i <= 5; i++ {
		remove(t, root, fmt.Sprintf("Laid-Back Camp/%02d.mkv", i))
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil || rep.Removed != 0 || rep.Held != 7 || len(rep.Problems) != 2 {
		t.Fatalf("removed %d held %d problems %+v, %v", rep.Removed, rep.Held, rep.Problems, err)
	}
	if n := len(episodeStates(t, st)); n != 6 {
		t.Errorf("%d episodes", n)
	}
}

func TestRenamedFileIsNotRemoved(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 6)
	// Organise (or the user) renames episode 2 and moves episode 4 into a season folder.
	if err := os.Rename(filepath.Join(root, filepath.FromSlash(bocchiFile(2))),
		filepath.Join(root, "Bocchi the Rock!", "Bocchi the Rock! - S01E02.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "Bocchi the Rock!", "Season 1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, filepath.FromSlash(bocchiFile(4))),
		filepath.Join(root, "Bocchi the Rock!", "Season 1", "Bocchi 04.mkv")); err != nil {
		t.Fatal(err)
	}
	rep, err := sc.Scan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Held != 0 || len(rep.Problems) != 0 {
		t.Errorf("held %d problems %v", rep.Held, rep.Problems)
	}
	recs := episodeStates(t, st)
	for ep := 1; ep <= 6; ep++ {
		if recs[ep].State != ledger.OnDisk {
			t.Errorf("episode %d is %s (%s)", ep, recs[ep].State, recs[ep].Reason)
		}
	}
	if !strings.HasSuffix(recs[2].LocalPath, "S01E02.mkv") || !strings.Contains(recs[4].LocalPath, "Season 1") {
		t.Errorf("links did not follow: %q %q", recs[2].LocalPath, recs[4].LocalPath)
	}
	hist, err := st.ListEpisodeHistory(ctx, bocchi, 2, 10)
	if err != nil || len(hist) != 1 {
		t.Errorf("episode 2 history: %+v, %v", hist, err)
	}
}

func TestOnlyFileOfSeriesDeleted(t *testing.T) {
	ctx := context.Background()
	root, st, sc := bocchiRoot(t, 1)
	touch(t, root, "Laid-Back Camp/01.mkv", "") // the root stays populated
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	remove(t, root, bocchiFile(1))
	rep, err := sc.Scan(ctx, false)
	if err != nil || rep.Removed != 1 || rep.Held != 0 {
		t.Fatalf("removed %d held %d, %v", rep.Removed, rep.Held, err)
	}
	if r := episodeStates(t, st)[1]; r.State != ledger.AcquiredRemoved {
		t.Errorf("episode 1: %+v", r)
	}
}

// TestUnreadableFolderKeepsRows: a folder that cannot be read keeps its rows and is
// recorded as a problem; the rest of the library is scanned and committed.
func TestUnreadableFolderKeepsRows(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a folder of mode 000")
	}
	ctx := context.Background()
	const frierenDir = "Sousou no Frieren"
	frieren := frierenDir + "/[SubsPlease] Sousou no Frieren - 01 (1080p).mkv"
	root, st, sc := bocchiRoot(t, 2)
	touch(t, root, frieren, "")
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(root, frierenDir)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	touch(t, root, bocchiFile(3), "")
	if _, err := sc.Scan(ctx, false); err != nil {
		t.Fatalf("scan: %v", err)
	}
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range files {
		have[f.Path] = f.Status == store.FilePresent
	}
	for _, p := range []string{bocchiFile(3), frieren} {
		if !have[p] {
			t.Errorf("%s not on record as present: %v", p, have)
		}
	}
	ps, err := LoadProblems(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Kind != ProblemUnreadable || !strings.Contains(ps[0].Message, frierenDir) ||
		!strings.Contains(ps[0].Message, "permission denied") {
		t.Errorf("problems = %+v", ps)
	}
}
