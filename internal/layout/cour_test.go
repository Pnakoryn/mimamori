// SPDX-License-Identifier: GPL-3.0-or-later

package layout_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/layout"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const (
	spyDir   = "Spy Show/Season 01"
	spyOneEp = 12
	spyTwoEp = 13
)

// cours is a catalog with a show split into two cours, "Spy Show" (one, 12 episodes) and
// "Spy Show Part 2" (two, 13 episodes), and a library.
type cours struct {
	*env
	one, two int64
}

// courEnv builds cours with the release files of the cours in parts (1 or 2) on disk.
// partOneEps is the first cour's episode count (0: unknown), partOneStatus its airing
// status: with FINISHED, recognition also renumbers an episode past its end into the second
// cour. Both cours share one layout folder, which the scanner gives to the series whose
// lock it reads last: swap swaps the IDs so that each order is tested.
func courEnv(t *testing.T, swap bool, partOneEps int, partOneStatus string, parts ...int) *cours {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c := &cours{one: 301, two: 302}
	if swap {
		c.one, c.two = c.two, c.one
	}
	y1, y2, n2 := 2025, 2026, spyTwoEp
	var n1 *int
	if partOneEps > 0 {
		n1 = &partOneEps
	}
	err = st.WithTx(ctx, func(tx *store.Tx) error {
		for _, s := range []struct {
			s   store.Series
			rel store.Relation
		}{
			{store.Series{ID: c.one, TitleRomaji: "Spy Show", Format: "TV", Episodes: n1, SeasonYear: &y1,
				AiringStatus: partOneStatus},
				store.Relation{Namespace: "anilist", RelatedID: strconv.FormatInt(c.two, 10), RelationType: "SEQUEL"}},
			{store.Series{ID: c.two, TitleRomaji: "Spy Show Part 2", Format: "TV", Episodes: &n2, SeasonYear: &y2,
				AiringStatus: "FINISHED"},
				store.Relation{Namespace: "anilist", RelatedID: strconv.FormatInt(c.one, 10), RelationType: "PREQUEL"}},
		} {
			s.s.ListStatus, s.s.Monitored = "CURRENT", true
			if err := tx.UpsertSeries(ctx, s.s); err != nil {
				return err
			}
			if err := tx.ReplaceTitles(ctx, s.s.ID, store.TitleMain, []store.SeriesTitle{{Title: s.s.TitleRomaji,
				Normalized: recognition.Normalize(s.s.TitleRomaji, recognition.LevelFull)}}); err != nil {
				return err
			}
			if err := tx.ReplaceRelations(ctx, s.s.ID, []store.Relation{s.rel}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := layout.Derive(ctx, st); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, part := range parts {
		title, n := "Spy Show", spyOneEp
		if part == 2 {
			title, n = "Spy Show Part 2", spyTwoEp
		}
		for ep := 1; ep <= n; ep++ {
			p := filepath.Join(root, title, fmt.Sprintf("[SubsPlease] %s - %02d (1080p).mkv", title, ep))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, fmt.Appendf(nil, "p%d-%d", part, ep), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	cat, err := recognition.LoadCatalog(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	c.env = &env{st: st, root: root, sc: library.New(st, recognition.NewEngine(recognition.Options{}, cat...),
		library.Options{Root: root, VideoExtensions: []string{"mkv"}})}
	return c
}

// plan plans both cours.
func (c *cours) plan(t *testing.T) []layout.Move {
	t.Helper()
	moves, err := layout.Plan(context.Background(), c.st, c.root, []int64{c.one, c.two})
	if err != nil {
		t.Fatal(err)
	}
	return moves
}

// spyFile is the layout name of show episode ep.
func spyFile(ep int) string {
	return fmt.Sprintf("%s/Spy Show - S01E%02d [SubsPlease][1080p].mkv", spyDir, ep)
}

// check checks the present files of series id: n episodes 1..n, named S01E(off+1)..,
// holding the content of the given part.
func (c *cours) check(t *testing.T, id int64, part, n, off int) {
	t.Helper()
	files, err := c.st.ListLocalFilesBySeries(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(f store.LocalFile) bool { return f.Status != store.FilePresent })
	if len(files) != n {
		t.Fatalf("series %d: %d present files, want %d: %+v", id, len(files), n, files)
	}
	for i, f := range files {
		ep := i + 1
		if f.Path != spyFile(ep+off) || f.EpFrom == nil || *f.EpFrom != float64(ep) {
			t.Errorf("series %d file %d: %s episode %v, want %s episode %d", id, i, f.Path, f.EpFrom, spyFile(ep+off), ep)
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(f.Path)))
		if want := fmt.Sprintf("p%d-%d", part, ep); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v, want %q", f.Path, b, err, want)
		}
	}
}

// roundTrip runs scan, Plan, Apply, scan, and checks that a second Plan is empty.
func (c *cours) roundTrip(t *testing.T) {
	t.Helper()
	c.scan(t)
	moves := c.plan(t)
	for _, m := range moves {
		if m.Reason != "" {
			t.Fatalf("Plan: %+v", m)
		}
	}
	if done, skipped := c.apply(t, nil, moves); done != len(moves) || len(skipped) != 0 {
		t.Fatalf("Apply: %d of %d done, skipped %+v", done, len(moves), skipped)
	}
	// A full scan, so every file is identified again from its new name.
	rep, err := c.sc.Scan(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 0 || len(rep.Unknown()) != 0 {
		t.Errorf("scan after Apply: removed %d, unknown %+v", rep.Removed, rep.Unknown())
	}
	if moves := c.plan(t); len(moves) != 0 {
		t.Errorf("second Plan: %+v", moves)
	}
}

func TestCourOffsetMapping(t *testing.T) {
	c := courEnv(t, false, spyOneEp, "FINISHED")
	for _, tc := range []struct {
		id  int64
		off int
	}{{c.one, 0}, {c.two, spyOneEp}} {
		s, err := c.st.GetSeries(context.Background(), tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if sm := s.ShowMapping; sm.Title != "Spy Show" || sm.Season == nil || *sm.Season != 1 || sm.EpOffset != tc.off {
			t.Errorf("series %d: mapping %+v, want Spy Show season 1 offset %d", tc.id, sm, tc.off)
		}
	}
}

func TestCourOffsetBothCours(t *testing.T) {
	for _, swap := range []bool{false, true} {
		t.Run(fmt.Sprint("swap=", swap), func(t *testing.T) {
			c := courEnv(t, swap, spyOneEp, "FINISHED", 1, 2)
			c.roundTrip(t)
			c.check(t, c.one, 1, spyOneEp, 0)
			c.check(t, c.two, 2, spyTwoEp, spyOneEp)
		})
	}
}

func TestCourOffsetSecondCourOnly(t *testing.T) {
	// Without FINISHED on the first cour, only the folder's layout (IdentifyInLayout) takes
	// "S01E13" back to the second cour's episode 1.
	for _, status := range []string{"FINISHED", ""} {
		t.Run("status="+status, func(t *testing.T) {
			c := courEnv(t, false, spyOneEp, status, 2)
			c.roundTrip(t)
			c.check(t, c.two, 2, spyTwoEp, spyOneEp)
			c.check(t, c.one, 1, 0, 0)
		})
	}
}

func TestCourOffsetUnknownFirstCour(t *testing.T) {
	c := courEnv(t, false, 0, "FINISHED", 2)
	if rep := c.scan(t); len(rep.Present()) != spyTwoEp {
		t.Fatalf("scan: %d present files, %+v", len(rep.Present()), rep.Files)
	}
	moves := c.plan(t)
	if len(moves) != spyTwoEp {
		t.Fatalf("Plan: %+v", moves)
	}
	for _, m := range moves {
		if m.SeriesID != c.two || m.To != "" || m.Reason != layout.ReasonNoMapping {
			t.Errorf("Plan: %+v, want no move with reason %q", m, layout.ReasonNoMapping)
		}
	}
}
