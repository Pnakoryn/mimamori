// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"fmt"
	"slices"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Title collisions of the fixture catalog that differ only in punctuation.
const (
	kaguya1, kaguya2   int64 = 101921, 112641 // "Love is War" / "Love is War?", 12 episodes each
	devil1, devil2     int64 = 15809, 130592  // "Part-Timer!" (13, 2013) / "Part-Timer!!" (12, 2022)
	dogDays1, dogDays2 int64 = 10155, 11783   // "Dog Days" / "Dog Days'", 13 episodes each
)

func TestMatchTied(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	e := newCorpusEngine(t, all)
	cases := []struct {
		title string
		want  []int64
	}{
		{"Kaguya-sama Love is War", []int64{kaguya1, kaguya2}},
		{"The Devil is a Part-Timer", []int64{devil1, devil2}},
		{"Kaguya-sama Love is War Season 2", nil}, // identified
		{"Hataraku Maou-sama!!", nil},             // told apart by punctuation
	}
	for _, tc := range cases {
		m := e.IdentifyTitle(tc.title)
		got := slices.Clone(m.Tied)
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("IdentifyTitle(%q).Tied = %v, want %v (%+v)", tc.title, m.Tied, tc.want, m)
		}
		if len(tc.want) > 0 && m.Identified {
			t.Errorf("IdentifyTitle(%q) is identified, want a tie", tc.title)
		}
	}
}

// episodes parses a numbered file name pattern; bare numbers ("%02d.mkv") are read the
// way the library scanner reads them.
func episodes(pattern string, from, to int) []release.Info {
	var out []release.Info
	for i := from; i <= to; i++ {
		info := release.Parse(fmt.Sprintf(pattern, i))
		if pattern == "%02d.mkv" {
			info = release.Info{Episodes: &release.Episodes{First: float64(i), Last: float64(i)}, Version: 1}
		}
		out = append(out, info)
	}
	return out
}

func TestSettle(t *testing.T) {
	all, _ := loadFixtureCatalog(t)
	e := newCorpusEngine(t, all)
	cases := []struct {
		name string
		tied []int64
		fc   FolderContents
		want int64 // 0: undecided
	}{
		{"year", []int64{devil1, devil2},
			FolderContents{Name: "The Devil is a Part-Timer (2022)", Files: episodes("%02d.mkv", 1, 12)}, devil2},
		{"episode count", []int64{devil1, devil2},
			FolderContents{Name: "x", Files: episodes("[G] Hataraku Maou-sama - %02d.mkv", 1, 13)}, devil1},
		{"stated season", []int64{kaguya1, kaguya2},
			FolderContents{Name: "x", Files: episodes("[G] Kaguya-sama Love is War S2 - %02d.mkv", 1, 12)}, kaguya2},
		{"own names", []int64{devil1, devil2},
			FolderContents{Name: "x", Files: episodes("[G] Hataraku Maou-sama!! - %02d.mkv", 1, 12)}, devil2},
		{"season folders", []int64{kaguya1, kaguya2},
			FolderContents{Name: "x", SeasonFolders: true, Files: episodes("%02d.mkv", 1, 12)}, kaguya1},
		{"punctuation", []int64{dogDays1, dogDays2},
			FolderContents{Name: "x", Files: episodes("[G] Dog Days' - %02d.mkv", 1, 13)}, dogDays2},
		{"a present question mark", []int64{kaguya1, kaguya2},
			FolderContents{Name: "x", Files: episodes("[G] Kaguya-sama wa Kokurasetai? - %02d.mkv", 1, 12)}, kaguya2},
		// Windows file names cannot hold "?": its absence does not make the files season 1.
		{"a missing question mark", []int64{kaguya1, kaguya2},
			FolderContents{Name: "x", Files: episodes("[G] Kaguya-sama wa Kokurasetai - %02d.mkv", 1, 12)}, 0},
		{"bare numbers", []int64{kaguya1, kaguya2},
			FolderContents{Name: "x", Files: episodes("%02d.mkv", 1, 12)}, 0},
		{"one odd name is no majority", []int64{devil1, devil2},
			FolderContents{Name: "x", Files: append(episodes("%02d.mkv", 1, 11),
				release.Parse("[G] Hataraku Maou-sama!! - 12.mkv"))}, 0},
		{"empty folder", []int64{kaguya1, kaguya2}, FolderContents{Name: "x"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := e.Settle(tc.tied, tc.fc)
			if tc.want == 0 {
				if m.Identified || len(m.Tied) < 2 {
					t.Fatalf("Settle = %+v, want undecided", m)
				}
				return
			}
			if !m.Identified || m.SeriesID != tc.want || m.Method != MethodContents || m.Tied != nil {
				t.Fatalf("Settle = %+v, want %d", m, tc.want)
			}
		})
	}
}

func TestUnsafeOnly(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"kaguya-sama wa kokurasetai?", "kaguya-sama wa kokurasetai", true},
		{"kaguya-sama: love is war", "kaguya-sama love is war", true},
		{"hataraku maou-sama!!", "hataraku maou-sama!", false}, // "!" is a file name character
		{"kaguya-sama wa kokurasetai", "kaguya-sama wa kokurasetai?", false},
	}
	for _, tc := range cases {
		if got := unsafeOnly(tc.a, tc.b); got != tc.want {
			t.Errorf("unsafeOnly(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
