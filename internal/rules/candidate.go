// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/release"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Candidate is one release offered for one series, with everything the rules can look at.
type Candidate struct {
	Release source.Release
	Info    release.Info
	Match   recognition.Match
	// Series is the catalog entry Match.SeriesID points at; nil when unknown. Series
	// fields read as zero values without it.
	Series *store.Series
	// Local is the copy of the episode already in the library, nil when there is none.
	Local *Local
	// SeedersUnknown is set when the release's source reports no seeder counts (an RSS feed
	// of one group): release.seeders then matches no condition instead of reading as 0, so a
	// "below min seeders" rule does not discard every release of that source.
	SeedersUnknown bool
}

// Local describes the episode file already in the library.
type Local struct {
	Group      string
	Resolution int
	Version    int
}

// episodes returns the candidate's episode range in the series' own numbering, falling
// back to the parsed numbers when identification did not produce any.
func (c *Candidate) episodes() *release.Episodes {
	if c.Match.Episodes != nil {
		return c.Match.Episodes
	}
	return c.Info.Episodes
}

// episodeCount is how many episodes the torrent holds, 0 when that is unknown (a season
// pack without numbers for a series whose length is unknown).
func (c *Candidate) episodeCount() int {
	if e := c.episodes(); e != nil {
		n := int(math.Floor(e.Last)) - int(math.Floor(e.First)) + 1
		return max(n, 1)
	}
	if !c.Info.IsBatch {
		return 1
	}
	if c.Series != nil && c.Series.Episodes != nil && *c.Series.Episodes > 0 {
		return *c.Series.Episodes
	}
	return 0
}

// sizePerEpisode is the torrent size divided by the episode count, 0 when either is unknown.
func (c *Candidate) sizePerEpisode() float64 {
	n := c.episodeCount()
	if n == 0 || c.Release.Size <= 0 {
		return 0
	}
	return float64(c.Release.Size) / float64(n)
}

type kind uint8

const (
	kindString kind = iota
	kindNumber
	kindBool
)

func (k kind) String() string {
	switch k {
	case kindNumber:
		return "number"
	case kindBool:
		return "bool"
	default:
		return "string"
	}
}

// value is a field's value for one candidate; only the member matching the field's kind is set.
type value struct {
	s string
	n float64
	b bool
}

type field struct {
	kind kind
	size bool // a byte count: values accept units and print as sizes
	get  func(c *Candidate) value
}

func str(f func(c *Candidate) string) field {
	return field{kind: kindString, get: func(c *Candidate) value { return value{s: f(c)} }}
}

func num(f func(c *Candidate) float64) field {
	return field{kind: kindNumber, get: func(c *Candidate) value { return value{n: f(c)} }}
}

func boolean(f func(c *Candidate) bool) field {
	return field{kind: kindBool, get: func(c *Candidate) value { return value{b: f(c)} }}
}

func bytesField(f func(c *Candidate) float64) field {
	fl := num(f)
	fl.size = true
	return fl
}

func seriesInt(c *Candidate, f func(s *store.Series) *int) float64 {
	if c.Series == nil {
		return 0
	}
	if p := f(c.Series); p != nil {
		return float64(*p)
	}
	return 0
}

func seriesStr(c *Candidate, f func(s *store.Series) string) string {
	if c.Series == nil {
		return ""
	}
	return f(c.Series)
}

// fields are the names a condition can test. Release fields come from the source, episode
// fields from the parsed name, match fields from identification, series fields from the
// catalog and local fields from the library.
var fields = map[string]field{
	"release.title":            str(func(c *Candidate) string { return c.Release.Title }),
	"release.source":           str(func(c *Candidate) string { return c.Release.Source }),
	"release.category":         str(func(c *Candidate) string { return c.Release.Category }),
	"release.size":             bytesField(func(c *Candidate) float64 { return float64(c.Release.Size) }),
	"release.size_per_episode": bytesField((*Candidate).sizePerEpisode),
	"release.seeders": num(func(c *Candidate) float64 {
		if c.SeedersUnknown {
			return math.NaN()
		}
		return float64(c.Release.Seeders)
	}),
	"release.leechers":  num(func(c *Candidate) float64 { return float64(c.Release.Leechers) }),
	"release.downloads": num(func(c *Candidate) float64 { return float64(c.Release.Downloads) }),
	"release.trusted":   boolean(func(c *Candidate) bool { return c.Release.Trusted }),
	"release.remake":    boolean(func(c *Candidate) bool { return c.Release.Remake }),

	"episode.title":      str(func(c *Candidate) string { return c.Info.Title }),
	"episode.group":      str(func(c *Candidate) string { return c.Info.Group }),
	"episode.resolution": num(func(c *Candidate) float64 { return float64(c.Info.Resolution) }),
	"episode.version":    num(func(c *Candidate) float64 { return float64(c.Info.Version) }),
	"episode.number": num(func(c *Candidate) float64 {
		if e := c.episodes(); e != nil {
			return e.First
		}
		return 0
	}),
	"episode.last": num(func(c *Candidate) float64 {
		if e := c.episodes(); e != nil {
			return e.Last
		}
		return 0
	}),
	"episode.count":     num(func(c *Candidate) float64 { return float64(c.episodeCount()) }),
	"episode.batch":     boolean(func(c *Candidate) bool { return c.Info.IsBatch }),
	"episode.video":     str(func(c *Candidate) string { return strings.Join(c.Info.VideoTerms, " ") }),
	"episode.audio":     str(func(c *Candidate) string { return c.Info.Audio.String() }),
	"episode.subs":      str(func(c *Candidate) string { return c.Info.Subs.String() }),
	"episode.codec":     str(func(c *Candidate) string { return c.Info.Codec.String() }),
	"episode.bit_depth": num(func(c *Candidate) float64 { return float64(c.Info.BitDepth) }),
	"episode.source":    str(func(c *Candidate) string { return c.Info.Source.String() }),
	"episode.type":      str(func(c *Candidate) string { return c.Info.Type.String() }),
	"episode.extension": str(func(c *Candidate) string { return c.Info.Extension }),

	"match.identified": boolean(func(c *Candidate) bool { return c.Match.Identified }),
	"match.confidence": num(func(c *Candidate) float64 { return c.Match.Confidence }),
	"match.method":     str(func(c *Candidate) string { return string(c.Match.Method) }),

	"series.id":            num(func(c *Candidate) float64 { return float64(c.Match.SeriesID) }),
	"series.title":         str(func(c *Candidate) string { return seriesStr(c, func(s *store.Series) string { return s.TitleRomaji }) }),
	"series.format":        str(func(c *Candidate) string { return seriesStr(c, func(s *store.Series) string { return s.Format }) }),
	"series.airing_status": str(func(c *Candidate) string { return seriesStr(c, func(s *store.Series) string { return s.AiringStatus }) }),
	"series.list_status":   str(func(c *Candidate) string { return seriesStr(c, func(s *store.Series) string { return s.ListStatus }) }),
	"series.episodes":      num(func(c *Candidate) float64 { return seriesInt(c, func(s *store.Series) *int { return s.Episodes }) }),
	"series.progress": num(func(c *Candidate) float64 {
		return seriesInt(c, func(s *store.Series) *int { return &s.Progress })
	}),

	"local.available": boolean(func(c *Candidate) bool { return c.Local != nil }),
	"local.group": str(func(c *Candidate) string {
		if c.Local == nil {
			return ""
		}
		return c.Local.Group
	}),
	"local.resolution": num(func(c *Candidate) float64 {
		if c.Local == nil {
			return 0
		}
		return float64(c.Local.Resolution)
	}),
	"local.version": num(func(c *Candidate) float64 {
		if c.Local == nil {
			return 0
		}
		return float64(c.Local.Version)
	}),
}

// Fields lists the names conditions can test, sorted.
func Fields() []string {
	out := make([]string, 0, len(fields))
	for k := range fields {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FieldOps maps every field to the operators its conditions accept, in display order.
func FieldOps() map[string][]string {
	out := make(map[string][]string, len(fields))
	for name, f := range fields {
		for _, op := range opsByKind[f.kind] {
			out[name] = append(out[name], string(op))
		}
	}
	return out
}

var sizeUnits = map[string]float64{
	"": 1, "b": 1,
	"kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
}

// parseSize reads "734003200", "700MiB", "1.5 GB".
func parseSize(s string) (float64, error) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, unicode.IsLetter)
	numPart, unit := s, ""
	if i >= 0 {
		numPart, unit = strings.TrimSpace(s[:i]), strings.ToLower(s[i:])
	}
	mult, ok := sizeUnits[unit]
	if !ok {
		return 0, fmt.Errorf("unknown size unit %q", unit)
	}
	n, err := strconv.ParseFloat(numPart, 64)
	if err != nil {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mult, nil
}

func formatSize(b float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for b >= 1024 && i < len(units)-1 {
		b /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", b)
	}
	return fmt.Sprintf("%.1f %s", b, units[i])
}

// ParseResolution reads a preferred resolution as written in the config: "1080p", "720",
// "4K".
func ParseResolution(s string) (int, error) {
	l := strings.ToLower(strings.TrimSpace(s))
	switch l {
	case "4k", "uhd":
		return 2160, nil
	}
	l = strings.TrimSuffix(strings.TrimSuffix(l, "p"), "i")
	n, err := strconv.Atoi(l)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad resolution %q", s)
	}
	return n, nil
}

func formatResolution(h int) string {
	if h == 0 {
		return "unknown"
	}
	return strconv.Itoa(h) + "p"
}
