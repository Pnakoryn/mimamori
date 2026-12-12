// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/release"
)

// renumberOffset moves every series of the fixture catalog away from its AniList ID, as
// series that came from another list first have internal IDs of their own.
const renumberOffset = 5_000_000_000

// renumbered returns the catalog with internal series IDs (AniList ID + renumberOffset),
// the AniList IDs as external IDs, and relations by series ID (Untracked outside it), the
// way LoadCatalog builds it from the store.
func renumbered(catalog []Series) []Series {
	tracked := map[int64]bool{}
	for _, s := range catalog {
		tracked[s.ID] = true
	}
	mapIDs := func(ids []int64) []int64 {
		out := make([]int64, len(ids))
		for i, id := range ids {
			if tracked[id] {
				out[i] = id + renumberOffset
			} else {
				out[i] = Untracked(int(id))
			}
		}
		return out
	}
	out := make([]Series, len(catalog))
	for i, s := range catalog {
		s.IDs = provider.IDs{{Namespace: provider.NSAniList, ID: strconv.FormatInt(s.ID, 10)}}
		s.ID += renumberOffset
		s.Sequels, s.Prequels, s.Parents = mapIDs(s.Sequels), mapIDs(s.Prequels), mapIDs(s.Parents)
		out[i] = s
	}
	return out
}

// summary is what must not change when only the series IDs do.
func summary(m Match, back func(int64) int64) string {
	eps := "-"
	if m.Episodes != nil {
		eps = fmt.Sprint(*m.Episodes)
	}
	tied := make([]int64, len(m.Tied))
	for i, id := range m.Tied {
		tied[i] = back(id)
	}
	return fmt.Sprintf("series %d identified %v conf %.4f method %s eps %s redirected %v ignored %v tied %v",
		back(m.SeriesID), m.Identified, m.Confidence, m.Method, eps, m.Redirected, m.Ignored, tied)
}

// TestCorpusWithInternalIDs runs the golden corpus against the same catalog with internal
// series IDs that differ from the AniList IDs: every identification, episode number and
// anime-relations redirect must come out the same.
func TestCorpusWithInternalIDs(t *testing.T) {
	catalog, _ := loadFixtureCatalog(t)
	cases := loadIDCorpus(t)
	base := newCorpusEngine(t, catalog)
	moved := newCorpusEngine(t, renumbered(catalog))
	tracked := map[int64]bool{}
	for _, s := range catalog {
		tracked[s.ID] = true
	}
	same := func(id int64) int64 { return id }
	back := func(id int64) int64 {
		switch {
		case id > renumberOffset:
			return id - renumberOffset
		case id < 0 && id > untrackedBase:
			return -id // an untracked AniList entry, as the AniList-keyed engine names it
		}
		return id
	}
	diff, redirected := 0, 0
	for _, c := range cases {
		bm := base.IdentifyName(c.Name)
		if bm.Redirected {
			redirected++
		}
		want := summary(bm, same)
		got := summary(moved.IdentifyName(c.Name), back)
		if got != want {
			diff++
			if diff <= 20 {
				t.Errorf("%s\n  AniList IDs:  %s\n  internal IDs: %s", c.Name, want, got)
			}
		}
	}
	if diff > 0 {
		t.Errorf("%d of %d cases differ", diff, len(cases))
	}
	if redirected < 10 {
		t.Errorf("only %d cases go through anime-relations: the comparison proves little", redirected)
	}
	t.Logf("%d cases, %d redirected by anime-relations", len(cases), redirected)
	// And the folder path (IdentifyIn), which walks the sequel chain from a hinted series.
	for _, c := range cases {
		if c.AniListID == nil || !tracked[*c.AniListID] {
			continue
		}
		info := release.Parse(c.Name)
		want := summary(base.IdentifyIn(info, *c.AniListID, 0.9), same)
		got := summary(moved.IdentifyIn(info, *c.AniListID+renumberOffset, 0.9), back)
		if got != want {
			t.Errorf("in the folder of %d: %s\n  AniList IDs:  %s\n  internal IDs: %s", *c.AniListID, c.Name, want, got)
		}
	}
}

// TestRedirectWithoutAniListID: a series the mapping has no AniList ID for is not
// redirected, and nothing else is redirected onto it by number.
func TestRedirectWithoutAniListID(t *testing.T) {
	e := NewEngine(Options{Relations: fakeRedirect{}},
		Series{ID: 7, IDs: provider.IDs{{Namespace: provider.NSMAL, ID: "1"}}, Format: "TV", Episodes: 12,
			Titles: []Title{{Text: "Mal Only", Kind: "main"}}},
		Series{ID: 8, IDs: provider.IDs{{Namespace: provider.NSAniList, ID: "7"}}, Format: "TV", Episodes: 12,
			Titles: []Title{{Text: "Other Show", Kind: "main"}}})
	if d, _, ok := e.relRedirect(7, 13); ok {
		t.Errorf("series without an AniList ID redirected to %d", d)
	}
	// Series 8 is AniList 7: the rule for AniList 7 applies to it, and its target (AniList
	// 99, untracked) is not mistaken for series 99.
	if d, ep, ok := e.relRedirect(8, 13); !ok || d != Untracked(99) || ep != 1 {
		t.Errorf("redirect of series 8 = %d %d %v", d, ep, ok)
	}
	if !slices.Equal([]int64{e.seriesOf(7)}, []int64{8}) {
		t.Errorf("seriesOf(7) = %d", e.seriesOf(7))
	}
}

// fakeRedirect moves episodes past 12 of AniList 7 to AniList 99.
type fakeRedirect struct{}

func (fakeRedirect) Redirect(id, ep int) (int, int, bool) {
	if id == 7 && ep > 12 {
		return 99, ep - 12, true
	}
	return id, ep, false
}
