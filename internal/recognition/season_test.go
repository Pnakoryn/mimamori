// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Regression tests: a release that states a season must not be identified as a
// different season the user tracks, whatever subset of the franchise is in the catalog.

// fixtureEngine builds an engine over the given entries of testdata/catalog only.
func fixtureEngine(t *testing.T, all []Series, ids ...int64) *Engine {
	t.Helper()
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var cat []Series
	for _, s := range all {
		if want[s.ID] {
			cat = append(cat, s)
		}
	}
	if len(cat) != len(ids) {
		t.Fatalf("catalog fixture has %d of the entries %v", len(cat), ids)
	}
	return newCorpusEngine(t, cat)
}

func TestStatedSeasonNotTracked(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	// SPY x FAMILY: 140960 season 1, 142838 its second cour ("Part 2" / "Cour 2"),
	// 158927 season 2, 177937 season 3. Attack on Titan: 99147 season 3, 104578 season 3
	// part 2.
	const s1, s1c2, s2, s3, aot3, aot3p2 = 140960, 142838, 158927, 177937, 99147, 104578
	tests := []struct {
		name    string
		catalog []int64
		release string
		id      int64 // the identified series; 0 = must not be identified
		eps     *release.Episodes
	}{
		{"Season N, only season 2", []int64{s2}, "[SubsPlease] SPY x FAMILY Season 3 - 02 (1080p) [ABCD1234].mkv", 0, nil},
		{"SN, only season 2", []int64{s2}, "[Erai-raws] SPY x FAMILY S3 - 02 [1080p].mkv", 0, nil},
		{"SNEnn, only season 2", []int64{s2}, "SPY x FAMILY S03E02 1080p WEB-DL.mkv", 0, nil},
		{"Nth Season, only season 2", []int64{s2}, "[Group] SPY x FAMILY 3rd Season - 02 [1080p].mkv", 0, nil},
		{"no season, only season 2", []int64{s2}, "[SubsPlease] SPY x FAMILY - 02 (1080p) [ABCD1234].mkv", 0, nil},
		{"season 2 itself", []int64{s2}, "[SubsPlease] SPY x FAMILY Season 2 - 03 (1080p) [ABCD1234].mkv", s2, eps(3, 3)},
		{"2nd Season itself", []int64{s2}, "[Group] SPY x FAMILY 2nd Season - 04 [1080p].mkv", s2, eps(4, 4)},
		{"Season N, only season 3", []int64{s3}, "[SubsPlease] SPY x FAMILY Season 2 - 03 (1080p) [ABCD1234].mkv", 0, nil},
		{"Season N, season 1 and its second cour", []int64{s1, s1c2}, "[SubsPlease] SPY x FAMILY Season 2 - 03 (1080p) [ABCD1234].mkv", 0, nil},
		{"SN, season 1 and its second cour", []int64{s1, s1c2}, "[Erai-raws] SPY x FAMILY S3 - 02 [1080p].mkv", 0, nil},
		{"Nth Season, season 1 and its second cour", []int64{s1, s1c2}, "[Group] SPY x FAMILY 2nd Season - 04 [1080p].mkv", 0, nil},
		{"season 1 with its second cour", []int64{s1, s1c2}, "[SubsPlease] SPY x FAMILY - 02 (1080p) [ABCD1234].mkv", s1, eps(2, 2)},
		{"Season N, only season 1", []int64{s1}, "[SubsPlease] SPY x FAMILY Season 2 - 03 (1080p) [ABCD1234].mkv", 0, nil},
		{"Season N, seasons 1 and 3", []int64{s1, s3}, "[SubsPlease] SPY x FAMILY Season 2 - 03 (1080p) [ABCD1234].mkv", 0, nil},
		{"season 3 with season 1", []int64{s1, s3}, "[SubsPlease] SPY x FAMILY Season 3 - 02 (1080p) [ABCD1234].mkv", s3, eps(2, 2)},
		{"Part 1, only part 2", []int64{aot3p2}, "[Kawaiika-Raws] (2018) Shingeki no Kyojin S3, Part 1 [BDRip 1920x1080 HEVC FLAC]", 0, nil},
		{"Part 1 with part 1", []int64{aot3, aot3p2}, "[Kawaiika-Raws] (2018) Shingeki no Kyojin S3, Part 1 [BDRip 1920x1080 HEVC FLAC]", aot3, nil},
		{"dash season in later section, only season 1", []int64{153288}, "[Sokudo] Kaijuu 8-gou | Kaiju No. 8 - S02 + OVA [1080p AV1][Dual Audio]", 0, nil},
		{"dash season in later section, seasons 1 and 2", []int64{153288, 178754}, "[Sokudo] Kaijuu 8-gou | Kaiju No. 8 - S02 + OVA [1080p AV1][Dual Audio]", 178754, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := fixtureEngine(t, all, tt.catalog...).IdentifyName(tt.release)
			if tt.id == 0 {
				if m.Identified {
					t.Fatalf("identified as %d (confidence %.2f, %s, episodes %v), want unidentified; notes %v",
						m.SeriesID, m.Confidence, m.Method, m.Episodes, m.Notes)
				}
				return
			}
			if !m.Identified || m.SeriesID != tt.id {
				t.Fatalf("got %d (confidence %.2f, identified %v), want %d; notes %v",
					m.SeriesID, m.Confidence, m.Identified, tt.id, m.Notes)
			}
			if tt.eps != nil && (m.Episodes == nil || *m.Episodes != *tt.eps) {
				t.Errorf("episodes = %v, want %v", m.Episodes, tt.eps)
			}
		})
	}
}

// TestCorpusSingleEntry tracks each corpus entry on its own and identifies the corpus
// releases of the rest of its franchise against it: the situation of a user who lists one
// season. A release that states a season or part above 1 must never be identified as the
// tracked entry. The other wrong IDs (names without a season that the franchise prefix
// pulls onto the tracked entry) are logged.
func TestCorpusSingleEntry(t *testing.T) {
	catalog, corpus := loadFixtureCatalog(t)
	cases := loadIDCorpus(t)
	byID := map[int64]*Series{}
	for i := range catalog {
		byID[catalog[i].ID] = &catalog[i]
	}
	franchise := map[int64]int64{}
	var find func(int64) int64
	find = func(id int64) int64 {
		if p, ok := franchise[id]; ok && p != id {
			r := find(p)
			franchise[id] = r
			return r
		}
		franchise[id] = id
		return id
	}
	for _, s := range catalog {
		for _, r := range append(append([]int64(nil), s.Sequels...), s.Prequels...) {
			if byID[r] != nil {
				if a, b := find(s.ID), find(r); a != b {
					franchise[max(a, b)] = min(a, b)
				}
			}
		}
	}
	byFranchise := map[int64][]idCase{}
	for _, c := range cases {
		if id := *c.AniListID; id != 0 && byID[id] != nil {
			byFranchise[find(id)] = append(byFranchise[find(id)], c)
		}
	}
	checked, stated, other := 0, 0, 0
	for _, s := range catalog {
		cs := byFranchise[find(s.ID)]
		if !corpus[s.ID] || len(cs) == 0 {
			continue
		}
		e := newCorpusEngine(t, []Series{s})
		for _, c := range cs {
			if *c.AniListID == s.ID {
				continue
			}
			checked++
			m := e.IdentifyName(c.Name)
			if !m.Identified {
				continue
			}
			info := release.Parse(c.Name)
			if info.Season > 1 || info.Part > 1 {
				stated++
				t.Errorf("only %d tracked: %q (season %d part %d, is %d) identified at %.2f (%s); notes %v",
					s.ID, c.Name, info.Season, info.Part, *c.AniListID, m.Confidence, m.Method, m.Notes)
				continue
			}
			other++
			t.Logf("only %d tracked: %q (is %d) identified at %.2f (%s)", s.ID, c.Name, *c.AniListID, m.Confidence, m.Method)
		}
	}
	t.Logf("%d releases checked against a single tracked entry: %d wrong IDs with a stated season, %d without", checked, stated, other)
}
