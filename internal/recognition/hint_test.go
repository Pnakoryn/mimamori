// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

func TestIdentifyIn(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	e := newCorpusEngine(t, all)
	const (
		mob1, mob2, mob3, mobOVA = 21507, 101338, 140439, 109819
		aot1, aot2               = 16498, 20958
		kaguya1                  = 101921
	)
	tests := []struct {
		name       string
		info       release.Info
		in         int64
		wantID     int64
		wantEps    []float64
		identified bool
	}{
		{"bare episode", release.Info{Episodes: &release.Episodes{First: 5, Last: 5}}, mob1, mob1, []float64{5, 5}, true},
		{"title is ignored", release.Info{Title: "Something Else", Episodes: &release.Episodes{First: 5, Last: 5}}, mob1, mob1, []float64{5, 5}, true},
		{"season from the root", release.Info{Season: 2, Episodes: &release.Episodes{First: 3, Last: 3}}, mob1, mob2, []float64{3, 3}, true},
		{"season counted from the root, not the folder's entry", release.Info{Season: 3, Episodes: &release.Episodes{First: 1, Last: 1}}, mob2, mob3, []float64{1, 1}, true},
		{"season 1 in a sequel's folder", release.Info{Season: 1, Episodes: &release.Episodes{First: 1, Last: 1}}, mob2, mob1, []float64{1, 1}, true},
		{"season folder without episodes", release.Info{Season: 2}, mob1, mob2, nil, true},
		{"missing season", release.Info{Season: 4, Episodes: &release.Episodes{First: 1, Last: 1}}, mob1, mob1, []float64{1, 1}, false},
		{"absolute numbering via anime-relations", release.Info{Episodes: &release.Episodes{First: 26, Last: 26}}, aot1, aot2, []float64{1, 1}, true},
		{"episode past the end", release.Info{Episodes: &release.Episodes{First: 30, Last: 30}}, mob3, mob3, []float64{30, 30}, false},
		{"the franchise's only special", release.Info{Type: release.TypeSpecial, Episodes: &release.Episodes{First: 1, Last: 1}}, mob1, mobOVA, []float64{1, 1}, true},
		{"several specials stay a mismatch", release.Info{Type: release.TypeSpecial, Episodes: &release.Episodes{First: 1, Last: 1}}, kaguya1, kaguya1, []float64{1, 1}, false},
		{"multi-episode file", release.Info{Episodes: &release.Episodes{First: 1, Last: 2}, IsBatch: true}, mob1, mob1, []float64{1, 2}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.info.Version = 1
			m := e.IdentifyIn(tt.info, tt.in, 0.97)
			if m.SeriesID != tt.wantID || m.Identified != tt.identified {
				t.Fatalf("got %d identified=%v (%.2f, %v), want %d identified=%v",
					m.SeriesID, m.Identified, m.Confidence, m.Notes, tt.wantID, tt.identified)
			}
			if m.Method != MethodFolder {
				t.Errorf("method = %s", m.Method)
			}
			if tt.wantEps == nil {
				return
			}
			if m.Episodes == nil || m.Episodes.First != tt.wantEps[0] || m.Episodes.Last != tt.wantEps[1] {
				t.Errorf("episodes = %v, want %v", m.Episodes, tt.wantEps)
			}
		})
	}
	if m := e.IdentifyIn(release.Info{Version: 1}, 999999999, 1); m.Method != MethodNone || m.Identified {
		t.Errorf("untracked series: %+v", m)
	}
	if m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: 1, Last: 1}}, mob1, 0.5); m.Identified {
		t.Errorf("a weak placement must not identify: %+v", m)
	}
}

func TestFranchise(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	e := newCorpusEngine(t, all)
	if !e.SameFranchise(21507, 109819) || !e.SameFranchise(140439, 21507) {
		t.Error("Mob Psycho 100 entries should share a franchise")
	}
	if e.SameFranchise(21507, 16498) {
		t.Error("Mob Psycho 100 and Shingeki no Kyojin share a franchise")
	}
	if r := e.Root(140439); r != 21507 {
		t.Errorf("Root(Mob Psycho 100 III) = %d", r)
	}
	if r := e.Root(999999999); r != 0 {
		t.Errorf("Root(untracked) = %d", r)
	}
}
