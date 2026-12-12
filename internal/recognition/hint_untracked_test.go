// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// A season the catalog lacks, one step past the folder's series with a single untracked
// SEQUEL, is that sequel: the suggestion names it.
func TestIdentifyInUntrackedNextSeason(t *testing.T) {
	show := func(sequels ...int64) Series {
		return Series{ID: 500, Format: "TV", Status: "FINISHED", Episodes: 12, Year: 2024,
			Titles: []Title{{Text: "Kaiju Show", Kind: store.TitleMain}}, Sequels: sequels}
	}
	tests := []struct {
		name    string
		sequels []int64
		season  int
		part    int
		wantID  int64
		note    string
	}{
		{"one untracked sequel", []int64{Untracked(178754)}, 2, 0, Untracked(178754), "season 2 is AniList 178754, which is not in the catalog"},
		{"two untracked sequels", []int64{Untracked(1), Untracked(2)}, 2, 0, 500, "the catalog has no season 2"},
		{"two seasons ahead", []int64{Untracked(178754)}, 3, 0, 500, "the catalog has no season 3"},
		{"later cour of the season", []int64{Untracked(178754)}, 2, 2, 500, "the catalog has no season 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newCorpusEngine(t, []Series{show(tt.sequels...)})
			m := e.IdentifyIn(release.Info{Season: tt.season, Part: tt.part, Version: 1, Episodes: eps(1, 1)}, 500, 0.97)
			if m.SeriesID != tt.wantID || m.Identified {
				t.Fatalf("got %d identified=%v %v, want %d unidentified", m.SeriesID, m.Identified, m.Notes, tt.wantID)
			}
			if !strings.Contains(strings.Join(m.Notes, "; "), tt.note) {
				t.Errorf("notes %v lack %q", m.Notes, tt.note)
			}
		})
	}
}
