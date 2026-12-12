// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode"
)

// corpusCase is one entry of testdata/releases/*.json; see its README for the conventions.
type corpusCase struct {
	Name       string    `json:"name"`
	Title      string    `json:"title"`
	AltTitles  []string  `json:"alt_titles"`
	Group      string    `json:"group"`
	Season     int       `json:"season"`
	Part       int       `json:"part"`
	Episodes   []float64 `json:"episodes"`
	EpisodeAlt float64   `json:"episode_alt"`
	Version    int       `json:"version"`
	Resolution int       `json:"resolution"`
	Source     string    `json:"source"`
	Audio      string    `json:"audio"`
	Subs       string    `json:"subs"`
	Codec      string    `json:"codec"`
	BitDepth   int       `json:"bit_depth"`
	IsBatch    bool      `json:"is_batch"`
	Type       string    `json:"type"`
	Year       int       `json:"year"`
	Checksum   string    `json:"checksum"`
	Extension  string    `json:"extension"`
	Ambiguous  bool      `json:"ambiguous"`
	Note       string    `json:"note"`

	file string
}

func loadCorpus(t testing.TB) []corpusCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "releases", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus files: %v", err)
	}
	sort.Strings(files)
	var all []corpusCase
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var cs []corpusCase
		if err := json.Unmarshal(b, &cs); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for i := range cs {
			cs[i].file = strings.TrimSuffix(filepath.Base(f), ".json")
		}
		all = append(all, cs...)
	}
	return all
}

// looseTitle is the comparison identification needs: case, punctuation and spacing do
// not matter because titles are normalised before lookup.
func looseTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func episodesOf(in Info) []float64 {
	switch e := in.Episodes; {
	case e == nil:
		return nil
	case e.Single():
		return []float64{e.First}
	default:
		return []float64{e.First, e.Last}
	}
}

func sameEpisodes(want, got []float64) bool {
	if len(want) == 2 && want[0] == want[1] {
		want = want[:1]
	}
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] != got[i] {
			return false
		}
	}
	return true
}

func typeName(t Type) string {
	if t == TypeTV {
		return ""
	}
	return t.String()
}

type field struct {
	name string
	// gate is the minimum accuracy over the whole corpus: 98 % for the ADR 0001 gate
	// fields, none for the rest (knownIssues pins every miss instead).
	gate float64
	ok   func(c corpusCase, in Info) bool
	show func(c corpusCase, in Info) string
}

var fields = []field{
	{"title~", 0.98,
		func(c corpusCase, in Info) bool { return looseTitle(in.Title) == looseTitle(c.Title) },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Title, c.Title) }},
	{"episodes", 0.98,
		func(c corpusCase, in Info) bool { return sameEpisodes(c.Episodes, episodesOf(in)) },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%v, want %v", episodesOf(in), c.Episodes) }},
	{"group", 0.98,
		func(c corpusCase, in Info) bool { return in.Group == c.Group },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Group, c.Group) }},
	// Language and format tags: gated at the same 98 % as the main fields.
	{"audio", 0.98, func(c corpusCase, in Info) bool { return in.Audio.String() == c.Audio },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Audio, c.Audio) }},
	{"subs", 0.98, func(c corpusCase, in Info) bool { return in.Subs.String() == c.Subs },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Subs, c.Subs) }},
	{"codec", 0.98, func(c corpusCase, in Info) bool { return in.Codec.String() == c.Codec },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Codec, c.Codec) }},
	{"bit_depth", 0.98, func(c corpusCase, in Info) bool { return in.BitDepth == c.BitDepth },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.BitDepth, c.BitDepth) }},
	{"title", 0, func(c corpusCase, in Info) bool { return in.Title == c.Title },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Title, c.Title) }},
	{"season", 0, func(c corpusCase, in Info) bool { return in.Season == c.Season },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.Season, c.Season) }},
	{"part", 0, func(c corpusCase, in Info) bool { return in.Part == c.Part },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.Part, c.Part) }},
	{"version", 0, func(c corpusCase, in Info) bool { return in.Version == max(c.Version, 1) },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.Version, max(c.Version, 1)) }},
	{"resolution", 0, func(c corpusCase, in Info) bool { return in.Resolution == c.Resolution },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.Resolution, c.Resolution) }},
	{"source", 0, func(c corpusCase, in Info) bool { return in.Source.String() == c.Source },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Source, c.Source) }},
	{"is_batch", 0, func(c corpusCase, in Info) bool { return in.IsBatch == c.IsBatch },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%v, want %v", in.IsBatch, c.IsBatch) }},
	{"type", 0, func(c corpusCase, in Info) bool { return typeName(in.Type) == c.Type },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", typeName(in.Type), c.Type) }},
	{"year", 0, func(c corpusCase, in Info) bool { return in.Year == c.Year },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%d, want %d", in.Year, c.Year) }},
	{"episode_alt", 0, func(c corpusCase, in Info) bool { return in.EpisodeAlt == c.EpisodeAlt },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%v, want %v", in.EpisodeAlt, c.EpisodeAlt) }},
	{"checksum", 0, func(c corpusCase, in Info) bool { return in.Checksum == c.Checksum },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Checksum, c.Checksum) }},
	{"extension", 0, func(c corpusCase, in Info) bool { return in.Extension == c.Extension },
		func(c corpusCase, in Info) string { return fmt.Sprintf("%q, want %q", in.Extension, c.Extension) }},
}

// TestCorpus is the quality gate from ADR 0001: title (normalised), episodes and group
// must each be right for at least 98 % of the golden corpus. On top of that every miss,
// on any field, must be a listed known issue, so a regression fails the test even while
// accuracy is above the gate. Set RELEASE_CORPUS_VERBOSE=1 to print every miss.
func TestCorpus(t *testing.T) {
	cases := loadCorpus(t)
	verbose := os.Getenv("RELEASE_CORPUS_VERBOSE") != ""
	seen := map[string]bool{}
	for _, f := range fields {
		ok := 0
		for _, c := range cases {
			in := Parse(c.Name)
			if f.ok(c, in) {
				ok++
				continue
			}
			if verbose {
				t.Logf("%-11s [%s] %s\n\tgot %s", f.name, c.file, c.Name, f.show(c, in))
			}
			key := f.name + " " + c.Name
			seen[key] = true
			if _, known := knownIssues[key]; !known {
				t.Errorf("%s: %s\n\tgot %s (not a known issue)", f.name, c.Name, f.show(c, in))
			}
		}
		acc := float64(ok) / float64(len(cases))
		t.Logf("%-11s %5.1f%% (%d/%d)", f.name, 100*acc, ok, len(cases))
		if acc < f.gate {
			t.Errorf("%s accuracy %.1f%% is below the %.1f%% gate", f.name, 100*acc, 100*f.gate)
		}
	}
	for key := range knownIssues {
		if !seen[key] {
			t.Errorf("known issue now passes, remove it from knownIssues: %s", key)
		}
	}
}

// knownIssues lists every corpus case the parser gets wrong, keyed by "<field> <name>",
// with the reason. The gate fields (title~, episodes, group) have none.
var knownIssues = map[string]string{
	// Labelling choices the parser does not follow.
	"season [HorribleSubs] Nanbaka ~ Batch 01-25 (S1) 01-13 (2nd Season) 01-12 [480p].mkv (Soft) (2016+2017) ~ [WolfPack]": "ambiguous multi-season batch; the (S1) label of the first sub-range is read as the season",
	"source [anime4life.] MM! Complete BD_1080p DTS-HD Dual Audio":                                                         "BD_1080p is read as BD; the corpus has no source here but bd for BD1080p",
	"source [tribute]_mcdull_movie_2016_[bd_1920x804_h265_10bit][6c26a202].mkv (a13522)":                                   "bd_1920x804 is read as BD; the corpus has no source",
	"is_batch [MeruMeruSubs] Hataraki Man - 01-02":                                                                         "a two-episode range is read as a double-episode file, as in numeric.json",
	"is_batch [shincaps] BOUNTY DOG ~Getsumen no Eve~ - 01-02 (Eisei Gekijou 1440x1080 MPEG2 AAC)":                         "a two-episode range is read as a double-episode file, as in numeric.json",

	// No episode number, so the pack rule decides and gets these wrong.
	"is_batch [Kawaiika-Raws] (2020) Kamisama ni Natta Hi | The Day I Became a God [BDRip 1920x1080 HEVC FLAC]":                  "a year without a season reads as a single film",
	"is_batch [Cleo] Kaze no Tani no Nausicaä | Nausicaä of the Valley of the Wind [Dual Audio 10bit BD1080p][HEVC-x265]":        "a film the name does not mark as one reads as a pack",
	"is_batch [Blasphemboys] Minna Agechau♡ / I'm All Yours / みんなあげちゃう♡ OVA (1987) [LD AVC FLAC]":                                "an OVA with a year reads as a single release",
	"is_batch [Anime Time] Kaiju No. 8 (Kaijuu 8-gou) - Hoshina's Day Off [1080p][HEVC 10bit x265][AAC][Dual-Audio] [Multi Sub]": "a special named only by its subtitle reads as a pack",
	"is_batch [Kametsu] DanMachi - OVA (BD 1080p Hi10 FLAC) [Dual-Audio]":                                                        "a single OVA without a file extension reads as a pack",

	// Types the name does not state; identification has them from AniList.
	"type [Abystoma] Crying Freeman 1-6 [Complete] (BD 720p) [Dual Audio]":                                                                                                                               "type not derivable from name",
	"type [shincaps] BOUNTY DOG ~Getsumen no Eve~ - 01-02 (Eisei Gekijou 1440x1080 MPEG2 AAC)":                                                                                                           "type not derivable from name",
	"type [Commie] Ghost in the Shell SAC_2045 - Sustainable War [69DF4071].mkv":                                                                                                                         "type not derivable from name",
	"type [Cleo] Kaze no Tani no Nausicaä | Nausicaä of the Valley of the Wind [Dual Audio 10bit BD1080p][HEVC-x265]":                                                                                    "type not derivable from name",
	"type [Kametsu] Fate/Stay Night: Heaven's Feel I. Presage Flower (2017) (BD 1080p Hi10 FLAC) [Dual-Audio]":                                                                                           "type not derivable from name",
	"type [Kametsu] Yu-Gi-Oh! The Dark Side of Dimensions (2016) (BD 1080p Hi10 FLAC) [Dual-Audio]":                                                                                                      "type not derivable from name",
	"type [smol] Liz and the Blue Bird (2018) (BD 1080p 1920x1036 HEVC Opus) [Dual Audio] | Liz to Aoi Tori":                                                                                             "type not derivable from name",
	"type [Polarwindz] Elf 17 (1987) (BD 1080p HEVC Opus)":                                                                                                                                               "type not derivable from name",
	"type [Beatrice-Raws] Wasurenagumo [BDRip 1920x1080 HEVC FLAC].mkv":                                                                                                                                  "type not derivable from name",
	"type [Commie] Tamako Love Story [BD 1080p AAC] [3A514F6F].mkv":                                                                                                                                      "type not derivable from name",
	"type [ZoroSenpai] Vampire Hunter D: Bloodlust (2000) v2 (BD 1080p AVC x264 8-bit DDP 5.1) [Dual-Audio]":                                                                                             "type not derivable from name",
	"type [Anime Time] Kaiju No. 8 (Kaijuu 8-gou) - Hoshina's Day Off [1080p][HEVC 10bit x265][AAC][Dual-Audio] [Multi Sub]":                                                                             "a special named only by its subtitle",
	"type [izu] Given ~ 10th mix (2025) [WEB 1080p x264 FLAC ENG] | ギヴン 10th mix OAD / OVA":                                                                                                              "OVA appears only in the alias section, which does not set the type",
	"type [PMR] Fate kaleid liner Prisma Illya Licht Nameless Girl (2021) (BD Remux 1080p AVC FLAC) | Fate/kaleid liner Prisma☆Illya: Licht - Namae no Nai Shoujo":                                       "type not derivable from name",
	"type [Yameii] The Prince of Tennis: A Gift from Atobe (2005) [English Dub] [CR WEB-DL 720p H264 AAC] [32313C73] (Tennis no Ouji-sama: Atobe kara no Okurimono - Kimi ni Sasageru Tennipri Matsuri)": "type not derivable from name",
}
