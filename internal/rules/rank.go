// SPDX-License-Identifier: GPL-3.0-or-later

package rules

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Criterion is one ranking criterion.
type Criterion string

// Ranking criteria. Earlier criteria in Ranking.Criteria decide first.
const (
	// CritPrefer: matching a higher-priority soft prefer rule wins.
	CritPrefer Criterion = "prefer"
	// CritAudio: the audio policy (MediaPrefs.Sub, Dual, Dub) decides; a better-liked kind of
	// audio wins ("prefer sub over dub").
	CritAudio Criterion = "audio"
	// CritSubtitles: soft subtitles beat hardsubs unless the hardsub policy says otherwise.
	CritSubtitles Criterion = "subtitles"
	// CritGroup: a better rank on the group priority lists wins; unlisted groups come last.
	CritGroup Criterion = "group"
	// CritResolution: an earlier entry of Ranking.Resolutions wins; unlisted come last.
	CritResolution Criterion = "resolution"
	// CritCodec: an earlier entry of MediaPrefs.Codecs wins; off while the list is empty.
	CritCodec Criterion = "codec"
	// CritBitDepth: an earlier entry of MediaPrefs.BitDepths wins; off while the list is empty.
	CritBitDepth Criterion = "bit_depth"
	// CritSource: an earlier entry of MediaPrefs.Sources wins; off while the list is empty.
	CritSource Criterion = "source"
	// CritVersion: the higher release version (v2 > v1) wins.
	CritVersion Criterion = "version"
	// CritTrusted: a trusted uploader wins.
	CritTrusted Criterion = "trusted"
	// CritSeeders: more seeders win.
	CritSeeders Criterion = "seeders"
	// CritSize: the per-episode size closest (by ratio) to the median of the accepted
	// candidates at the same resolution in the bucket wins; unknown sizes come last.
	CritSize Criterion = "size"
)

// critTiebreak is the implicit last step: info hash, then title, then input position.
const critTiebreak Criterion = "tiebreak"

var allCriteria = []Criterion{CritPrefer, CritAudio, CritSubtitles, CritGroup, CritResolution,
	CritCodec, CritBitDepth, CritSource, CritVersion, CritTrusted, CritSeeders, CritSize}

// Ranking configures how accepted candidates are ordered.
type Ranking struct {
	Criteria []Criterion `json:"criteria"`
	// Resolutions are the preferred resolutions, best first ("1080p", "720p").
	Resolutions []string `json:"resolutions"`
	// Media holds the language and format preferences, global and per series. Nil means
	// the defaults (WithMedia).
	Media *MediaConfig `json:"media,omitempty"`
}

// WithMedia returns rk with Media set: the default preferences when it has none.
func WithMedia(rk Ranking) Ranking {
	if rk.Media == nil {
		rk.Media = &MediaConfig{}
	}
	return rk
}

// DefaultRanking is the ranking of the issue: prefer rules, then group, resolution,
// version, trusted, seeders, size.
func DefaultRanking(resolutions []string) Ranking {
	return Ranking{Criteria: slices.Clone(allCriteria), Resolutions: slices.Clone(resolutions), Media: &MediaConfig{}}
}

// Validate checks the criteria names (no unknown, no duplicates) and resolutions.
func (rk Ranking) Validate() error {
	seen := map[Criterion]bool{}
	for _, c := range rk.Criteria {
		if !slices.Contains(allCriteria, c) {
			return fmt.Errorf("rules: unknown ranking criterion %q", c)
		}
		if seen[c] {
			return fmt.Errorf("rules: duplicate ranking criterion %q", c)
		}
		seen[c] = true
	}
	for _, s := range rk.Resolutions {
		if _, err := ParseResolution(s); err != nil {
			return fmt.Errorf("rules: ranking: %w", err)
		}
	}
	if rk.Media != nil {
		return rk.Media.Validate()
	}
	return nil
}

// rankKey holds a candidate's value for every criterion, computed once per bucket.
type rankKey struct {
	idx      int
	prefer   []bool
	group    string
	groupRk  int
	groupOwn bool
	media    mediaClass
	res      int
	resRk    int
	version  int
	trusted  bool
	seeders  int
	size     float64 // per episode, 0 unknown
	median   float64
	sizeDist float64
	hash     string
	title    string
}

func (e *Engine) keys(cands []Candidate, idx []int) []rankKey {
	ks := make([]rankKey, len(idx))
	byRes := map[int][]float64{}
	for i, ci := range idx {
		c := &cands[ci]
		k := rankKey{
			idx: ci, group: c.Info.Group, res: c.Info.Resolution, version: c.Info.Version,
			trusted: c.Release.Trusted, seeders: c.Release.Seeders, size: c.sizePerEpisode(),
			hash: c.Release.InfoHash, title: c.Release.Title,
		}
		k.media = e.media.For(c.Match.SeriesID).classify(&c.Info)
		k.groupRk, k.groupOwn = e.groups.rank(c.Match.SeriesID, c.Info.Group)
		k.resRk = len(e.resRank) + 1
		if r, ok := e.resRank[k.res]; ok {
			k.resRk = r
		}
		for _, r := range e.soft {
			ok, _ := r.matches(c)
			k.prefer = append(k.prefer, ok)
		}
		if k.size > 0 {
			byRes[k.res] = append(byRes[k.res], k.size)
		}
		ks[i] = k
	}
	medians := map[int]float64{}
	for res, sizes := range byRes {
		sort.Float64s(sizes)
		n := len(sizes)
		if n%2 == 1 {
			medians[res] = sizes[n/2]
		} else {
			medians[res] = (sizes[n/2-1] + sizes[n/2]) / 2
		}
	}
	for i := range ks {
		ks[i].sizeDist = math.Inf(1)
		if ks[i].size > 0 {
			ks[i].median = medians[ks[i].res]
			ks[i].sizeDist = math.Abs(math.Log(ks[i].size / ks[i].median))
		}
	}
	return ks
}

func cmpBool(a, b bool) int { // true first
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compare orders two keys: negative when a ranks before b. It returns the criterion that
// decided. The result is never 0 for keys of different candidates.
func (e *Engine) compare(a, b *rankKey) (int, Criterion) {
	for _, c := range e.ranking {
		var d int
		switch c {
		case CritPrefer:
			for i := range a.prefer {
				if d = cmpBool(a.prefer[i], b.prefer[i]); d != 0 {
					break
				}
			}
		case CritAudio:
			d = cmpInt(a.media.audio, b.media.audio)
		case CritSubtitles:
			d = cmpInt(a.media.subs, b.media.subs)
		case CritCodec:
			d = cmpInt(a.media.codec, b.media.codec)
		case CritBitDepth:
			d = cmpInt(a.media.depth, b.media.depth)
		case CritSource:
			d = cmpInt(a.media.source, b.media.source)
		case CritGroup:
			d = cmpInt(a.groupRk, b.groupRk)
		case CritResolution:
			d = cmpInt(a.resRk, b.resRk)
		case CritVersion:
			d = cmpInt(b.version, a.version)
		case CritTrusted:
			d = cmpBool(a.trusted, b.trusted)
		case CritSeeders:
			d = cmpInt(b.seeders, a.seeders)
		case CritSize:
			d = cmpFloat(a.sizeDist, b.sizeDist)
		default:
			// The tiebreak follows the loop: d stays 0.
		}
		if d != 0 {
			return d, c
		}
	}
	if d := strings.Compare(a.hash, b.hash); d != 0 {
		return d, critTiebreak
	}
	if d := strings.Compare(a.title, b.title); d != 0 {
		return d, critTiebreak
	}
	return cmpInt(a.idx, b.idx), critTiebreak
}

// rank sorts one bucket and writes rank and reasons into res.
func (e *Engine) rank(cands []Candidate, idx []int, res []Result) {
	ks := e.keys(cands, idx)
	sort.Slice(ks, func(i, j int) bool { d, _ := e.compare(&ks[i], &ks[j]); return d < 0 })
	n := len(ks)
	for pos := range ks {
		r := &res[ks[pos].idx]
		r.Rank, r.Of = pos+1, n
		head := fmt.Sprintf("ranked %s of %d", ordinal(pos+1), n)
		var why string
		switch {
		case n == 1:
		case pos == 0:
			why = e.explain(&ks[0], &ks[1])
		default:
			why = e.explain(&ks[pos], &ks[pos-1])
		}
		if why != "" {
			head += ": " + why
		}
		r.Reasons = append(append([]string{head}, e.lowerReasons(&ks[pos], &ks[0], pos)...), r.Reasons...)
	}
}

// explain says why x and y are ordered as they are, from x's side: "group rank 2 vs 1
// (Erai-raws vs SubsPlease)".
func (e *Engine) explain(x, y *rankKey) string {
	_, c := e.compare(x, y)
	return e.explainBy(c, x, y)
}

// explainBy says how x and y differ on criterion c, from x's side.
func (e *Engine) explainBy(c Criterion, x, y *rankKey) string {
	switch c {
	case CritPrefer:
		for i := range x.prefer {
			if x.prefer[i] != y.prefer[i] {
				return fmt.Sprintf("prefer rule %q %s vs %s", e.soft[i].Name, matched(x.prefer[i]), matched(y.prefer[i]))
			}
		}
	case CritAudio:
		return fmt.Sprintf("audio: %s vs %s", x.media.audioWhy, y.media.audioWhy)
	case CritSubtitles:
		return fmt.Sprintf("subtitles: %s vs %s", subsWhy(x), subsWhy(y))
	case CritCodec:
		return fmt.Sprintf("codec preference: %s vs %s", x.media.codecWhy, y.media.codecWhy)
	case CritBitDepth:
		return fmt.Sprintf("bit depth preference: %s vs %s", x.media.depthWhy, y.media.depthWhy)
	case CritSource:
		return fmt.Sprintf("source preference: %s vs %s", x.media.sourceWhy, y.media.sourceWhy)
	case CritGroup:
		return fmt.Sprintf("group rank %s vs %s (%s vs %s)", groupRank(x), groupRank(y), groupName(x), groupName(y))
	case CritResolution:
		return fmt.Sprintf("resolution %s vs %s (preference %s vs %s)",
			formatResolution(x.res), formatResolution(y.res), e.resPref(x), e.resPref(y))
	case CritVersion:
		return fmt.Sprintf("version v%d vs v%d", x.version, y.version)
	case CritTrusted:
		return fmt.Sprintf("%s vs %s", trusted(x.trusted), trusted(y.trusted))
	case CritSeeders:
		return fmt.Sprintf("seeders %d vs %d", x.seeders, y.seeders)
	case CritSize:
		return fmt.Sprintf("size per episode %s vs %s (median %s)", sizeOrUnknown(x.size), sizeOrUnknown(y.size),
			formatSize(math.Max(x.median, y.median)))
	default:
		// Tiebreak: the text below.
	}
	return "tie on every criterion, ordered by info hash"
}

func matched(b bool) string {
	if b {
		return "matched"
	}
	return "not matched"
}

func trusted(b bool) string {
	if b {
		return "trusted"
	}
	return "not trusted"
}

func groupRank(k *rankKey) string {
	if k.groupRk == unlisted {
		return "unlisted"
	}
	return strconv.Itoa(k.groupRk)
}

func groupName(k *rankKey) string {
	name := k.group
	if name == "" {
		name = "no group"
	}
	if k.groupOwn {
		name += ", series list"
	}
	return name
}

func (e *Engine) resPref(k *rankKey) string {
	if k.resRk > len(e.resRank) {
		return "unlisted"
	}
	return strconv.Itoa(k.resRk)
}

func sizeOrUnknown(b float64) string {
	if b <= 0 {
		return "unknown"
	}
	return formatSize(b)
}

func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

func subsWhy(k *rankKey) string {
	if k.media.subsWhy == "" {
		return "not hardsubbed"
	}
	return k.media.subsWhy
}

// lowerReasons names what puts k below the bucket's best on each media criterion in use:
// "ranked lower: English dub". The winner has none.
func (e *Engine) lowerReasons(k, best *rankKey, pos int) []string {
	if pos == 0 {
		return nil
	}
	var out []string
	worse := func(c Criterion, score func(m *mediaClass) int, why string) {
		if !slices.Contains(e.ranking, c) || why == "" {
			return
		}
		if score(&best.media) < score(&k.media) {
			out = append(out, "ranked lower: "+why)
		}
	}
	worse(CritAudio, func(m *mediaClass) int { return m.audio }, k.media.audioWhy)
	worse(CritSubtitles, func(m *mediaClass) int { return m.subs }, k.media.subsWhy)
	worse(CritCodec, func(m *mediaClass) int { return m.codec }, k.media.codecWhy)
	worse(CritBitDepth, func(m *mediaClass) int { return m.depth }, k.media.depthWhy)
	worse(CritSource, func(m *mediaClass) int { return m.source }, k.media.sourceWhy)
	return out
}
