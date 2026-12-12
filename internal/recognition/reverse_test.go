// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Re:Zero: the rule "21355:67-85 -> 189046:1-19!" makes SubsPlease's "- 80" the 4th
// season's episode 14. Only the 4th season is in the catalog.
func TestReverseRelationsUntrackedSource(t *testing.T) {
	const (
		rezero1, rezero2, rezero2b, rezero3, rezero4 = 21355, 108632, 119661, 163134, 189046
	)
	all, _ := loadFixtureCatalog(t)
	var cat []Series
	for _, s := range all {
		switch s.ID {
		case rezero1, rezero2, rezero2b, rezero3:
		default:
			cat = append(cat, s)
		}
	}
	e := newCorpusEngine(t, cat)

	t.Run("folder", func(t *testing.T) {
		for ep, want := range map[float64]float64{80: 14, 81: 15, 82: 16, 85: 19} {
			m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: ep, Last: ep}}, rezero4, 0.97)
			if !m.Identified || m.SeriesID != rezero4 || m.Episodes == nil || m.Episodes.First != want || !m.Redirected {
				t.Errorf("- %v: %+v", ep, m)
			}
		}
		m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: 80, Last: 82}, IsBatch: true}, rezero4, 0.97)
		if !m.Identified || m.Episodes == nil || m.Episodes.First != 14 || m.Episodes.Last != 16 {
			t.Errorf("- 80-82: %+v", m)
		}
		// 86 is past the rule's range and the entry's end.
		if m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: 86, Last: 86}}, rezero4, 0.97); m.Identified {
			t.Errorf("- 86: %+v", m)
		}
		// The entry's own numbers stay as they are.
		if m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: 14, Last: 14}}, rezero4, 0.97); !m.Identified ||
			m.Episodes.First != 14 || m.Redirected {
			t.Errorf("- 14: %+v", m)
		}
	})

	t.Run("name", func(t *testing.T) {
		tests := []struct {
			name       string
			identified bool
			want       float64
		}{
			{"[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 80 (1080p) [ABCD1234].mkv", true, 14},
			{"[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 82 (1080p) [ABCD1234].mkv", true, 16},
			{"[Erai-raws] Re:Zero kara Hajimeru Isekai Seikatsu - 80 [1080p]", true, 14},
			// Season 1's own numbers: season 1 is not in the catalog, so this is not the 4th season.
			{"[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 14 (1080p) [ABCD1234].mkv", false, 0},
			// Past every rule.
			{"[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 90 (1080p) [ABCD1234].mkv", false, 0},
			// A stated later season does not number on.
			{"[Group] Re Zero kara Hajimeru Isekai Seikatsu S2 - 80 [1080p]", false, 0},
		}
		for _, tt := range tests {
			m := e.IdentifyName(tt.name)
			if m.Identified != tt.identified {
				t.Errorf("%s: identified=%v (%d %.2f %s %v)", tt.name, m.Identified, m.SeriesID, m.Confidence, m.Method, m.Notes)
				continue
			}
			if tt.identified && (m.SeriesID != rezero4 || m.Episodes == nil || m.Episodes.First != tt.want || m.Method != MethodRelations) {
				t.Errorf("%s: %d %v %s", tt.name, m.SeriesID, m.Episodes, m.Method)
			}
			if m.Identified && m.SeriesID != rezero4 {
				t.Errorf("%s: wrong series %d", tt.name, m.SeriesID)
			}
		}
	})

	t.Run("source tracked", func(t *testing.T) {
		full := newCorpusEngine(t, all)
		m := full.IdentifyName("[SubsPlease] Re Zero kara Hajimeru Isekai Seikatsu - 80 (1080p) [ABCD1234].mkv")
		if !m.Identified || m.SeriesID != rezero4 || m.Episodes.First != 14 || m.Method == MethodRelations {
			t.Errorf("forward redirect: %+v", m)
		}
	})
}

// Two untracked sources lead into the same entry for the same episode: which one the name
// means cannot be told, so nothing is identified.
func TestReverseRelationsAmbiguous(t *testing.T) {
	tab, err := relations.Parse(strings.NewReader(`::rules
# Alpha Show -> Gamma Show
- 1|1|10:13-24 -> 3|3|30:1-12
# Beta Show -> Gamma Show
- 2|2|20:15-26 -> 3|3|30:1-12
`))
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(Options{Relations: tab}, Series{ID: 30, Format: "TV", Status: "FINISHED", Episodes: 12,
		Titles: []Title{{Text: "Gamma Show", Kind: store.TitleMain}}})
	m := e.IdentifyIn(release.Info{Version: 1, Episodes: &release.Episodes{First: 20, Last: 20}}, 30, 0.97)
	if m.Identified || !strings.Contains(strings.Join(m.Notes, ";"), "2 anime-relations rules") {
		t.Errorf("folder: %+v", m)
	}
	if m := e.IdentifyName("[G] Alpha Show - 20 [1080p]"); m.Identified {
		t.Errorf("name: %+v", m)
	}
	// Only one source covers 14: Alpha's episode 14 is Gamma's 2.
	if m := e.IdentifyName("[G] Alpha Show - 14 [1080p]"); !m.Identified || m.SeriesID != 30 || m.Episodes.First != 2 {
		t.Errorf("single rule: %+v", m)
	}
	if m := e.IdentifyName("[G] Beta Show - 14 [1080p]"); m.Identified {
		t.Errorf("another source's title: %+v", m)
	}
}
