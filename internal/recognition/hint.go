// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"slices"
	"sort"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Folder hints: the library scanner knows which series a folder belongs to, so a file
// inside it ("01.mkv", "Show - 05.mkv" in "Show/Season 2/") is identified against that
// series instead of by its title.

// IdentifyIn identifies a release the caller already places in series seriesID, such as
// a file inside a library folder mapped to that series. The titles in info are ignored;
// what the name says about season, part, type and episodes still counts:
//   - a stated season or part is counted from the franchise's first entry (a file "S02E03"
//     in the folder of season 1 belongs to season 2);
//   - a movie, OVA or special type moves to the one entry of that format in the franchise,
//     and stays a type mismatch when there is none or more than one;
//   - the episodes are redirected and checked as in Identify (anime-relations, absolute
//     numbering along the SEQUEL chain).
//
// base is the confidence of the placement itself (the folder mapping's). Failed checks
// lower it as usual, so a file whose numbers do not fit the series stays unidentified.
func (e *Engine) IdentifyIn(info release.Info, seriesID int64, base float64) Match {
	return e.IdentifyInLayout(info, seriesID, base, Layout{})
}

// Layout is the show mapping of the folder's series in its layout season folder: a name
// carrying season Season numbers the series' episodes from Offset+1 (layout.Plan names a
// file S{Season}E{episode+Offset}). The zero Layout is no layout folder.
type Layout struct {
	Season, Offset int
}

// IdentifyInLayout is IdentifyIn for a folder with a layout. A name that carries the
// layout's season and an episode above its offset is in layout numbering: it stays in the
// folder's series, with the offset taken off ("S01E13" in the folder of a second cour laid
// out from episode 13 is its episode 1). Any other name is identified as by IdentifyIn, so
// "S01E05" there, an episode of the first cour, still moves to the season's first entry.
func (e *Engine) IdentifyInLayout(info release.Info, seriesID int64, base float64, l Layout) Match {
	e.mu.RLock()
	defer e.mu.RUnlock()

	en := e.series[seriesID]
	if en == nil {
		return Match{Method: MethodNone}
	}
	c := &cand{id: en.ID, method: MethodFolder, title: firstTitle(en), rank: kindRank(""), score: min(base, 1)}

	// A season-0 layout needs the name's own S00 marker: a bare "Show - 05" states no season.
	inLayout := (l.Season > 0 && info.Season == l.Season) || (l.Season == 0 && l.Offset != 0 && info.S00)
	switch off := float64(l.Offset); {
	case inLayout && info.Episodes != nil && info.Episodes.First > off:
		eps := *info.Episodes
		eps.First, eps.Last = eps.First-off, eps.Last-off
		info.Episodes = &eps
		c.notes = append(c.notes, "season "+strconv.Itoa(l.Season)+" of the folder's show mapping")
	case info.Season > 1 || info.Part > 1 || (info.Season == 1 && en.isEpisodic()):
		e.hintSeason(c, en, &info)
	}
	if t := info.Type; t != release.TypeTV && !fractional(&info) {
		if cur := e.series[c.id]; cur != nil && !slices.Contains(typeFormats[t], cur.Format) {
			e.hintType(c, t)
		}
	}
	e.resolve(c, &info)
	return e.decide([]*cand{c})
}

// hintSeason moves c to the season or part the name states.
func (e *Engine) hintSeason(c *cand, en *entry, info *release.Info) {
	var (
		target   *entry
		sure, ok bool
	)
	if info.Season >= 1 {
		root := e.root(en)
		target, sure, ok = e.seasonEntry(root, info.Season, info.Part)
		if !ok && root.ID != en.ID {
			target, sure, ok = e.seasonEntry(en, info.Season, info.Part)
		}
	} else {
		target, sure, ok = e.partEntry(en, info.Part)
	}
	switch {
	case ok:
		if target.ID != en.ID {
			c.id, c.title = target.ID, firstTitle(target)
			c.notes = append(c.notes, "season "+strconv.Itoa(max(info.Season, 1))+" reached through SEQUEL relations from the folder's series")
		}
		if !sure {
			c.score = min(c.score, scoreSequelUnsure)
			c.notes = append(c.notes, "the SEQUEL chain branched")
		}
	case e.longRunning(en, info.Episodes):
		c.score -= penaltyLongRunning
		c.notes = append(c.notes, "long-running entry: the season number is the group's own split")
	default:
		c.disq = true
		// A part above 1 is a later cour of the season; the untracked sequel is its first.
		if id := e.missingSeason(e.root(en), info.Season); info.Season > 1 && info.Part <= 1 && id != 0 {
			id = -max(id, -id) // negative: an entry outside the catalog (Engine.Remove leaves a positive one)
			c.id, c.title = id, ""
			// resolve takes penaltyUntracked off for the entry outside the catalog, in place of
			// penaltySeasonMissing.
			c.notes = append(c.notes, "season "+strconv.Itoa(info.Season)+" is AniList "+strconv.FormatInt(-id, 10)+", which is not in the catalog")
			return
		}
		c.score -= penaltySeasonMissing
		c.notes = append(c.notes, "the catalog has no season "+strconv.Itoa(info.Season)+" for the folder's series")
	}
}

// hintType moves c to the single entry of the franchise whose format fits t. When there is
// none, or several, c stays and checkType reports the mismatch.
func (e *Engine) hintType(c *cand, t release.Type) {
	var fits []*entry
	for _, id := range e.franchise(c.id) {
		if en := e.series[id]; en != nil && slices.Contains(typeFormats[t], en.Format) {
			fits = append(fits, en)
		}
	}
	switch len(fits) {
	case 1:
		c.id, c.title = fits[0].ID, firstTitle(fits[0])
		c.notes = append(c.notes, "the only "+t.String()+" entry of the folder's franchise")
	case 0:
	default:
		c.notes = append(c.notes, strconv.Itoa(len(fits))+" "+t.String()+" entries in the folder's franchise")
	}
}

// SameFranchise reports whether two catalog entries are connected through SEQUEL,
// PREQUEL or PARENT relations (in either direction) between tracked entries.
func (e *Engine) SameFranchise(a, b int64) bool {
	if a == b {
		return true
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return slices.Contains(e.franchise(a), b)
}

// franchise returns every tracked entry connected to id, id included, sorted.
func (e *Engine) franchise(id int64) []int64 {
	if e.series[id] == nil {
		return nil
	}
	// Relations are stored on one side only for untracked or one-way links, so the graph
	// is made undirected first.
	adj := map[int64][]int64{}
	for _, en := range e.series {
		for _, ids := range [][]int64{en.Sequels, en.Prequels, en.Parents} {
			for _, o := range ids {
				if e.series[o] != nil {
					adj[en.ID] = append(adj[en.ID], o)
					adj[o] = append(adj[o], en.ID)
				}
			}
		}
	}
	seen := map[int64]bool{id: true}
	queue := []int64{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, o := range adj[cur] {
			if !seen[o] {
				seen[o] = true
				queue = append(queue, o)
			}
		}
	}
	out := make([]int64, 0, len(seen))
	for o := range seen {
		out = append(out, o)
	}
	sort.Slice(out, func(i, k int) bool { return out[i] < out[k] })
	return out
}

// firstTitle is the entry's strongest title, for notes and Match.Title.
func firstTitle(en *entry) string {
	if len(en.titles) == 0 {
		return ""
	}
	return en.titles[0].text
}

// Root is the first episodic entry of the series' franchise, following PREQUEL relations
// (the series itself when it has none); 0 when the series is not in the catalog.
func (e *Engine) Root(id int64) int64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	en := e.series[id]
	if en == nil {
		return 0
	}
	return e.root(en).ID
}
