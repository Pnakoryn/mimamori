// SPDX-License-Identifier: GPL-3.0-or-later

// Package release parses torrent release names such as
// "[SubsPlease] Sousou no Frieren S2 - 10 (1080p) [7D35515E].mkv" into a typed Info.
//
// The approach follows Anitomy's ideas (split the name into bracketed groups and words,
// classify words against keyword tables, find the numbers with ordered heuristics and take
// the title from what is left), reimplemented from scratch. Rules that Anitomy leaves to
// later stages are part of the parser: scene "-GROUP" suffixes, alternative titles after
// "|" and "/", Part/Cour markers, CJK markers, ".5" specials, batch detection and numbers
// that belong to the title. The golden corpus in testdata/releases is the specification;
// see docs/adr/0001-release-parser.md and testdata/releases/README.md.
package release

// Type is the kind of release. The zero value is a regular TV episode or season.
type Type uint8

// Release types.
const (
	TypeTV Type = iota
	TypeMovie
	TypeOVA
	TypeONA
	TypeSpecial
)

func (t Type) String() string {
	switch t {
	case TypeMovie:
		return "movie"
	case TypeOVA:
		return "ova"
	case TypeONA:
		return "ona"
	case TypeSpecial:
		return "special"
	default:
		return "tv"
	}
}

// Source is the medium a release was made from. The zero value means the name does not say.
type Source uint8

// Release sources.
const (
	SourceUnknown Source = iota
	SourceBD
	SourceWeb
	SourceDVD
	SourceTV
	SourceLD
	// SourceCinema is a cinema recording (CAM, telesync, telecine).
	SourceCinema
)

func (s Source) String() string {
	switch s {
	case SourceBD:
		return "bd"
	case SourceWeb:
		return "web"
	case SourceDVD:
		return "dvd"
	case SourceTV:
		return "tv"
	case SourceLD:
		return "ld"
	case SourceCinema:
		return "cinema"
	default:
		return ""
	}
}

// Episodes is an inclusive range of episode numbers. A single episode has First == Last.
// Numbers can be fractional ("12.5").
type Episodes struct {
	First, Last float64
}

// Single reports whether the range holds exactly one episode.
func (e Episodes) Single() bool { return e.First == e.Last }

// Info is everything Parse can read from a release name. Fields the name does not state
// keep their zero value, except Version, which is 1.
type Info struct {
	// Title is the primary series title with group, markers and tags removed and "."/"_"
	// separators turned into spaces. Punctuation inside the title is kept.
	Title string
	// AltTitles are other names for the show found in the name (after "|" or "/", in
	// trailing parentheses). Best effort; identification may use them as extra candidates.
	AltTitles []string
	// Group is the release group: the leading "[...]", or a scene-style "-GROUP" suffix.
	Group string
	// Season is the stated season number (0 when none is stated; S00 is reported as
	// Type == TypeSpecial instead).
	Season int
	// S00 marks a stated season 0 ("S00E05", "Season 0"): Season stays 0 either way.
	S00 bool
	// Part is a split-cour marker ("Part 2", "Cour 1"), 0 when absent.
	Part int
	// Episodes is nil when the name has no episode number.
	Episodes *Episodes
	// EpisodeTitle is free text after a " - " that follows the title and is not an episode
	// number or a tag ("Kaiju No. 8 (Kaijuu 8-gou) - Hoshina's Day Off"). Best effort;
	// identification tries "title + episode title" as a more specific name.
	EpisodeTitle string
	// EpisodeAlt is an alternative (usually absolute) episode number given next to the
	// primary one, 0 when absent.
	EpisodeAlt float64
	// Version is the release revision ("v2" → 2); 1 when not stated.
	Version int
	// Resolution is the frame height ("1080p" → 1080, "1920x1080" → 1080, "4K" → 2160).
	Resolution int
	// VideoTerms are codec and bit-depth tags as written ("HEVC", "x265", "10bit").
	VideoTerms []string
	// Audio, DubLanguage, Subs, Codec and BitDepth are the language and format tags; see
	// media.go. BitDepth is 8 or 10, 0 when the name does not say.
	Audio       Audio
	DubLanguage string // "English" for an English dub; empty when unnamed
	Subs        Subs
	Codec       Codec
	BitDepth    int
	Source      Source
	// Recording is the cinema-recording tag as written, upper-cased ("CAM", "HDTS"); set
	// only with SourceCinema.
	Recording string
	Type      Type
	Year      int
	// Checksum is the CRC32 in brackets, upper-case.
	Checksum string
	// Extension is the file extension without the dot, when the name ends in one.
	Extension string
	// IsBatch is true when the torrent holds more than one episode: a range, a Batch or
	// Complete keyword, or a season pack without an episode number.
	IsBatch bool
}
