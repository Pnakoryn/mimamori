// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// TestSeasonWalkAndRedirects pins the season walk and anime-relations redirection against
// the whole fixture catalog: a sequel's own title with its season number is that
// sequel, and a redirect that lands out of range is not redirected a second time.
func TestSeasonWalkAndRedirects(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	e := newCorpusEngine(t, all)
	tests := []struct {
		name string
		id   int64 // the identified series; 0 = must not be identified
		eps  *release.Episodes
	}{
		// A sequel's own title plus its season number, as the default organise template
		// names it.
		{"Mob Psycho 100 II - S02E05 [SubsPlease][1080p].mkv", 101338, eps(5, 5)},
		{"Overlord II - S02E05 [SubsPlease][1080p].mkv", 98437, eps(5, 5)},
		{"Boku no Hero Academia 2 - S02E05 [SubsPlease][1080p].mkv", 21856, eps(5, 5)},
		{"Sword Art Online II - S02E05 [SubsPlease][1080p].mkv", 20594, eps(5, 5)},
		{"Mushoku Tensei II - Isekai Ittara Honki Dasu - S02E05 [SubsPlease][1080p].mkv", 146065, eps(5, 5)},
		{"Kekkon Yubiwa Monogatari II - S02E05 [SubsPlease][1080p].mkv", 176298, eps(5, 5)},
		// The Final Season's own rule (17-75 -> its second part) lands out of range; the
		// root's rule places the absolute number.
		{"[SubsPlease] Shingeki no Kyojin (The Final Season) - 60 (1080p).mkv", 110277, eps(1, 1)},
		{"[SubsPlease] Shingeki no Kyojin (The Final Season) - 68 (1080p).mkv", 110277, eps(9, 9)},
		{"[SubsPlease] Shingeki no Kyojin (The Final Season) - 75 (1080p).mkv", 110277, eps(16, 16)},
		{"[SubsPlease] Shingeki no Kyojin - 60 (1080p).mkv", 110277, eps(1, 1)},
		{"[Group] Shingeki no Kyojin - 60-75 [1080p].mkv", 110277, eps(1, 16)},
		// Identified without the relations walk too.
		{"[SubsPlease] Sousou no Frieren - 12v2 (1080p).mkv", 154587, eps(12, 12)},
		{"[Group] Mob Psycho 100 2nd Season - 03 [1080p].mkv", 101338, eps(3, 3)},
		{"Mob Psycho 100 - S02E05 [SubsPlease][1080p].mkv", 101338, eps(5, 5)},
		{"Overlord - S02E05 [1080p].mkv", 98437, eps(5, 5)},
		{"[Group] Sousou no Frieren - 01-28 [BD][1080p].mkv", 154587, eps(1, 28)},
		{"[SubsPlease] Sousou no Frieren (2023) - 10 (1080p).mkv", 154587, eps(10, 10)},
		{"[SubsPlease] Mob Psycho 100 - 05 (1080p).mkv", 21507, eps(5, 5)},
		{"[Group] Steins;Gate 0 - 05 [1080p].mkv", 21127, eps(5, 5)},
		{"[Group] Jujutsu Kaisen 0 [1080p].mkv", 131573, eps(1, 1)},
		{"[Group] 86 - Eighty Six - 12 [1080p].mkv", 131586, eps(1, 1)},
		{"[Group] Shingeki no Kyojin - 24.5 [1080p].mkv", 16498, eps(24.5, 24.5)},
		{"[Group] Shingeki no Kyojin OVA - 02 [1080p].mkv", 18397, eps(2, 2)},
		{"[Group] Meitantei Conan - 1150 [1080p].mkv", 235, eps(1150, 1150)},
		// Not identified.
		{"[Group] 86 - 05 [1080p].mkv", 0, nil},
		{"[Group] Mob Psycho 100 - 100 [1080p].mkv", 0, nil},
		{"[SubsPlease] Chainsaw Man - 13 (1080p).mkv", 0, nil},
		{"[Group] Overlord S4 - 14 [1080p].mkv", 0, nil},
		{"[SubsPlease] Sousou no Frieren (2026) - 10 (1080p).mkv", 0, nil},
		// A part marker without a season above 1 counts from the matched entry: the root
		// walk is for a stated season.
		{"[Group] ジョジョの奇妙な冒険 スターダストクルセイダース Part 2 - 03 [1080p].mkv", 20799, eps(3, 3)},
		{"[Group] ジョジョの奇妙な冒険 スターダストクルセイダース S1 Part 2 - 03 [1080p].mkv", 20799, eps(3, 3)},
		{"[Group] Douluo Dalu: Nu Shi Mo Zhan Part 2 - 03 [1080p].mkv", 155092, eps(3, 3)},
		// The root's rules must not place a number the named entry's own rule cannot place
		// in an earlier season.
		{"[Group] Shingeki no Kyojin: The Final Season - 33 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 34 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 35 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 36 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 37 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 38 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 39 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 40 [1080p].mkv", 0, nil},
		{"[Group] Shingeki no Kyojin: The Final Season - 41 [1080p].mkv", 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := e.IdentifyName(tt.name)
			if tt.id == 0 {
				if m.Identified {
					t.Fatalf("identified as %d %+v (%.2f), want unidentified", m.SeriesID, m.Episodes, m.Confidence)
				}
				return
			}
			if !m.Identified || m.SeriesID != tt.id || m.Episodes == nil || *m.Episodes != *tt.eps {
				t.Fatalf("got %d %+v (%.2f, identified %v), want %d %+v", m.SeriesID, m.Episodes, m.Confidence, m.Identified, tt.id, tt.eps)
			}
		})
	}
}
