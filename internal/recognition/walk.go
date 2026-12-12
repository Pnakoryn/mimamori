// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"regexp"
	"slices"
)

// Relation walks over SEQUEL/PREQUEL links. Only entries in the catalog are visited, so a
// season the user does not track breaks the chain.

// prev is the preceding entry: an episodic prequel if there is one, else any prequel.
func (e *Engine) prev(en *entry) *entry {
	return e.pick(en.Prequels, true)
}

// nextSeason is the following episodic entry. With bridge it looks through one
// non-episodic sequel (a film between two seasons). sure is false when the choice was not
// obvious.
func (e *Engine) nextSeason(en *entry, bridge bool) (*entry, bool) {
	if n := e.pick(en.Sequels, false); n != nil {
		return n, e.countEpisodic(en.Sequels) == 1
	}
	if !bridge {
		return nil, false
	}
	var found *entry
	ways := 0
	for _, id := range en.Sequels {
		if mid := e.series[id]; mid != nil && !mid.isEpisodic() {
			if n := e.pick(mid.Sequels, false); n != nil {
				if found == nil {
					found = n
				}
				ways++
			}
		}
	}
	return found, ways == 1
}

// pick returns the episodic entry among ids (earliest year, then lowest ID). With
// fallback, a non-episodic entry is returned when no episodic one exists.
func (e *Engine) pick(ids []int64, fallback bool) *entry {
	var best, other *entry
	for _, id := range ids {
		n := e.series[id]
		if n == nil {
			continue
		}
		if !n.isEpisodic() {
			if other == nil || n.ID < other.ID {
				other = n
			}
			continue
		}
		if best == nil || n.Year < best.Year || (n.Year == best.Year && n.ID < best.ID) {
			best = n
		}
	}
	if best == nil && fallback {
		return other
	}
	return best
}

func (e *Engine) countEpisodic(ids []int64) int {
	n := 0
	for _, id := range ids {
		if s := e.series[id]; s != nil && s.isEpisodic() {
			n++
		}
	}
	return n
}

// root is the first episodic entry of en's franchise, following prequels.
func (e *Engine) root(en *entry) *entry {
	r, _ := e.rootDepth(en)
	return r
}

// rootDepth is root plus the number of prequel steps from en to it.
func (e *Engine) rootDepth(en *entry) (*entry, int) {
	root, depth := en, 0
	seen := map[int64]bool{en.ID: true}
	steps := 0
	for cur := e.prev(en); cur != nil && !seen[cur.ID]; cur = e.prev(cur) {
		seen[cur.ID] = true
		steps++
		if cur.isEpisodic() {
			root, depth = cur, steps
		}
	}
	return root, depth
}

// precedes reports whether en is an earlier entry of later's franchise: following prequels
// from later reaches en.
func (e *Engine) precedes(en, later *entry) bool {
	seen := map[int64]bool{later.ID: true}
	for cur := e.prev(later); cur != nil && !seen[cur.ID]; cur = e.prev(cur) {
		if cur.ID == en.ID {
			return true
		}
		seen[cur.ID] = true
	}
	return false
}

// seasonEntry finds the entry for season N, part P, counting from en.
//
// A sequel's own title with its season number ("Mob Psycho 100 II" S2, the name the
// default organise template gives) is that sequel: when the name states a season above 1
// and counting N seasons from the franchise root lands on en, en is the season. Otherwise
// the matched title names the first season of its run ("Bleach: Sennen Kessen-hen" S4 is
// its fourth cour, not the fourth season of Bleach), so the count starts at en. Without a
// season above 1 (a part marker alone) the count starts at en and the root is the
// fallback: "Stardust Crusaders Part 2" is the cour after the matched entry, not the
// matched entry as the root's second part. Split-cour
// continuations ("Season 3 Part 2") do not start a new season. ok is false when the chain
// does not reach that far; sure is false when it had to guess at a branch.
func (e *Engine) seasonEntry(en *entry, season, part int) (target *entry, sure, ok bool) {
	season = max(season, 1)
	if !en.isEpisodic() {
		if season == 1 && part <= 1 {
			return en, true, true
		}
		return nil, false, false
	}
	starts := []*entry{en, e.root(en)}
	if season > 1 {
		slices.Reverse(starts)
	}
	for _, start := range starts {
		// A walk from the root counts only when it lands on en.
		if t, s, ok := e.walkSeasons(start, season, part, false); ok && (start == en || t.ID == en.ID) {
			return t, s, true
		}
	}
	// Streaming services number cours that AniList calls parts as seasons ("Bleach:
	// Sennen Kessen-hen" S4 is its "Part 4"). Not when the season walk stopped at a sequel
	// the catalog does not have: that untracked entry may be the season the name means
	// ("SPY x FAMILY Season 2" with only season 1 and its second cour tracked).
	if part <= 1 && !e.stopsAtUntracked(en, season) {
		return e.walkSeasons(en, season, 0, true)
	}
	return nil, false, false
}

// stopsAtUntracked reports whether the SEQUEL walk from en towards season stops at an
// entry with a sequel that is not in the catalog.
func (e *Engine) stopsAtUntracked(en *entry, season int) bool {
	cur, _, stopped := e.walkStop(en, season)
	return stopped && e.untrackedSequel(cur)
}

// walkStop follows the SEQUEL walk from en towards season. When the chain ends short of it,
// it returns the last entry reached, the season that entry is and stopped = true.
func (e *Engine) walkStop(en *entry, season int) (cur *entry, reached int, stopped bool) {
	cur = en
	seen := map[int64]bool{cur.ID: true}
	n := 1
	for n < season {
		next, _ := e.nextSeason(cur, true)
		if next == nil || seen[next.ID] {
			return cur, n, true
		}
		seen[next.ID] = true
		if !e.isContinuation(next, cur) {
			n++
		}
		cur = next
	}
	return cur, n, false
}

// missingSeason is the single sequel outside the catalog that the walk from en stops at
// exactly one season short of season: that sequel is the season. 0 when there is none, or
// several, or the gap is wider.
func (e *Engine) missingSeason(en *entry, season int) int64 {
	cur, reached, stopped := e.walkStop(en, season)
	if !stopped || reached != season-1 {
		return 0
	}
	var missing int64
	for _, id := range cur.Sequels {
		if e.series[id] != nil {
			continue
		}
		if missing != 0 {
			return 0
		}
		missing = id
	}
	return missing
}

// untrackedSequel reports whether en has a SEQUEL relation to an entry not in the catalog.
func (e *Engine) untrackedSequel(en *entry) bool {
	for _, id := range en.Sequels {
		if e.series[id] == nil {
			return true
		}
	}
	return false
}

func (e *Engine) walkSeasons(start *entry, season, part int, cours bool) (*entry, bool, bool) {
	// Long walks pass many places where AniList and the groups split a show differently
	// ("Stardust Crusaders - Egypt-hen"), so they are never sure.
	cur, sure := start, season <= maxSureSeason
	seen := map[int64]bool{cur.ID: true}
	for n := 1; n < season; {
		next, s := e.nextSeason(cur, true)
		if next == nil || seen[next.ID] {
			return nil, false, false
		}
		seen[next.ID] = true
		sure = sure && s
		if cours || !e.isContinuation(next, cur) {
			n++
		}
		cur = next
	}
	if part > 1 {
		t, s, ok := e.partEntry(cur, part)
		return t, sure && s, ok
	}
	return cur, sure, true
}

// partEntry follows split-cour continuations from en to part P (en is part 1).
func (e *Engine) partEntry(en *entry, part int) (*entry, bool, bool) {
	cur, sure := en, true
	for p := 1; p < part; p++ {
		next, s := e.nextSeason(cur, false)
		if next == nil || !e.isContinuation(next, cur) {
			return nil, false, false
		}
		sure = sure && s
		cur = next
	}
	return cur, sure, true
}

// maxSureSeason is the highest season a SEQUEL walk can reach and still be sure.
const maxSureSeason = 4

// laterPartOf reports whether one of en's titles is the title with lookup key season
// followed by a part or cour marker > 1 ("Shingeki no Kyojin Season 3 Part 2" for
// "Shingeki no Kyojin Season 3").
func (e *Engine) laterPartOf(en *entry, season string) bool {
	for _, t := range en.titles {
		m := rePartMarker.FindStringSubmatch(t.f.trigrams)
		if m != nil && m[2]+m[3] != "1" && lookupForm(m[1]) == season {
			return true
		}
	}
	return false
}

var rePartMarker = regexp.MustCompile(`^(.*?)\s*(?:\b(?:part|cour)\s*(\d+)|\b(\d+)(?:st|nd|rd|th)\s+(?:part|cour))\b`)

// isContinuation reports whether en is a later part of the season prev started: one of its
// titles is a title of prev followed by a part/cour marker > 1.
func (e *Engine) isContinuation(en, prev *entry) bool {
	prevKeys := map[string]bool{}
	for _, t := range prev.titles {
		k := t.f.lookup
		if m := rePartMarker.FindStringSubmatch(t.f.trigrams); m != nil {
			k = lookupForm(m[1])
		}
		prevKeys[k] = true
	}
	for _, t := range en.titles {
		m := rePartMarker.FindStringSubmatch(t.f.trigrams)
		if m == nil {
			continue
		}
		if n := m[2] + m[3]; n != "1" && prevKeys[lookupForm(m[1])] {
			return true
		}
	}
	return false
}
