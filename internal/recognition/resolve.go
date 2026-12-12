// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"math"
	"slices"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/release"
)

// resolve redirects and validates the episodes of c and applies the format, type and year
// checks.
func (e *Engine) resolve(c *cand, info *release.Info) {
	if !c.numberUsed && info.Episodes != nil {
		eps := *info.Episodes
		c.eps = &eps
	}
	if c.eps != nil {
		e.resolveEpisodes(c, info)
	}
	en := e.series[c.id]
	if en == nil {
		c.score -= penaltyUntracked
		c.disq = true
		c.notes = append(c.notes, "the episodes belong to an entry that is not in the catalog")
		return
	}
	if c.eps == nil {
		switch m := en.maxEpisode(); {
		case en.Episodes == 1 && !info.IsBatch:
			c.eps = &release.Episodes{First: 1, Last: 1}
		case info.IsBatch && m > 0:
			last := m
			if en.Status == "RELEASING" {
				last = m - 1 // the next airing episode is not out yet
			}
			if last >= 1 {
				c.eps = &release.Episodes{First: 1, Last: float64(last)}
			}
		}
	}

	if en.Status == "NOT_YET_RELEASED" {
		c.score -= penaltyUnreleased
		c.disq = true
		c.notes = append(c.notes, "the entry has not started airing")
	}
	e.checkType(c, en, info)
	if info.Episodes == nil && info.EpisodeTitle != "" && !c.specific {
		c.score -= penaltyEpisodeTitle
		c.disq = true
		c.notes = append(c.notes, "the name has an episode title but no episode number")
	}
	if info.IsBatch && en.Episodes == 1 && !c.specific {
		c.score -= penaltyBatchSingle
		c.notes = append(c.notes, "the name is a batch, the entry has one episode")
	}
	if info.Season >= 1 && !en.isEpisodic() && !c.specific && c.method != MethodSeason {
		c.score -= penaltySeasonFormat
		c.disq = true
		c.notes = append(c.notes, "the name gives a season, the entry is "+en.Format)
	}
	if info.Year > 0 && en.Year > 0 {
		switch d := info.Year - en.Year; {
		case d >= -1 && d <= 1:
			c.score += bonusYear
		case info.Season > 1:
			// "Title (2019) Season 3": the year names the franchise, not this season.
		default:
			c.score -= penaltyYear
			c.disq = true
			c.notes = append(c.notes, "the name's year "+strconv.Itoa(info.Year)+" does not match "+strconv.Itoa(en.Year))
		}
	}
}

// checkType compares the release type the name states with the entry's format. The
// parser cannot always tell (a film often has no "Movie" in its name), so an unstated
// type is only held against an entry when the name has episode numbers a film cannot have.
func (e *Engine) checkType(c *cand, en *entry, info *release.Info) {
	t := info.Type
	if t == release.TypeSpecial && fractional(info) {
		t = release.TypeTV // ".5" recaps and specials are numbered inside the TV entry
	}
	formats := typeFormats
	switch {
	case t == release.TypeTV:
		if en.Format == "MOVIE" && c.eps != nil && c.eps.Last > 1 {
			c.score -= penaltyType
			c.disq = true
			c.notes = append(c.notes, "the entry is a movie but the name has episode numbers")
		}
	case en.Format == "":
	case slices.Contains(formats[t], en.Format):
		c.score += bonusType
	case c.specific:
		// The entry's own title carries the type ("Title OVA"): trust it.
	default:
		c.score -= penaltyType
		c.disq = true
		c.notes = append(c.notes, "the name says "+t.String()+", the entry is "+en.Format)
	}
}

// typeFormats are the AniList formats a release type stated in a name can be.
var typeFormats = map[release.Type][]string{
	release.TypeMovie:   {"MOVIE"},
	release.TypeOVA:     {"OVA", "SPECIAL"},
	release.TypeSpecial: {"SPECIAL", "OVA", "ONA", "TV_SHORT"},
	release.TypeONA:     {"ONA"},
}

// resolveEpisodes applies anime-relations redirection and checks the episode range. When
// the episodes are past the end of the entry, it tries the relations of the franchise's
// first entry, the relations that lead into the entry from an untracked one, and then
// renumbering along the sequel chain (absolute numbering). The first entry's relations may
// keep the episodes in the entry or move them to a later one; a destination before the
// entry disqualifies the candidate.
func (e *Engine) resolveEpisodes(c *cand, info *release.Info) {
	special := info.Type == release.TypeSpecial && !fractional(info)
	id, epsIn, notes, redirected := c.id, c.eps, len(c.notes), c.redirected
	first := e.redirect(c, c.id)
	if first {
		c.redirected = true
	}
	en := e.series[c.id]
	if en == nil || e.inRange(en, c.eps) {
		return
	}
	if first {
		// The entry's own rule sent the episodes past the end of its destination
		// ("Shingeki no Kyojin: The Final Season - 60" by the rule for its absolute
		// numbering): the number was not that numbering. Start over from the entry and the
		// name's number; the translated number means nothing to the root's rules.
		c.id, c.eps, c.notes, c.redirected = id, epsIn, c.notes[:notes], redirected
		if en = e.series[id]; en == nil {
			return
		}
	}
	if root := e.root(en); root != nil && root.ID != en.ID {
		eps, notes := c.eps, len(c.notes)
		if e.redirect(c, root.ID) {
			to := e.series[c.id]
			if to != nil && e.precedes(to, en) {
				// The title names en, the root's rules place the number in an entry before
				// it ("Shingeki no Kyojin: The Final Season - 33" would be Season 2 episode
				// 8): the name contradicts itself, and renumbering from en would be a guess.
				c.id, c.eps = en.ID, eps
				c.notes = append(c.notes[:notes], "anime-relations places episode "+formatEp(eps.Last)+" in an entry before this one")
				c.score -= penaltyOutOfRange
				c.disq = true
				return
			}
			c.redirected = true
			if en = to; en == nil || e.inRange(en, c.eps) {
				return
			}
		}
	}
	if e.reverse(c, en) {
		return
	}
	if to, eps, ok := e.absolute(en, *c.eps); ok {
		c.id, c.eps, c.redirected = to.ID, &eps, true
		c.score -= penaltyAbsolute
		c.notes = append(c.notes, "episodes renumbered along the sequel chain")
		return
	}
	if e.spansSequels(en, *c.eps) || e.endsElsewhere(en, *c.eps) {
		c.eps = &release.Episodes{First: c.eps.First, Last: float64(en.Episodes)}
		c.score -= penaltySpans
		c.notes = append(c.notes, "the batch continues past this entry; only this entry's episodes count")
		return
	}
	if special && c.real && !en.isEpisodic() {
		// The name is the special's own title; the group numbers its specials its own way
		// ("Otona e no Kaidan S00E15").
		c.score -= penaltySpecialRange
		c.eps = nil // which of the entry's episodes it is cannot be told
		c.notes = append(c.notes, "special numbered differently from the catalog")
		return
	}
	c.score -= penaltyOutOfRange
	c.disq = true
	c.notes = append(c.notes, "episode "+formatEp(c.eps.Last)+" is past the end of the entry")
}

// endsElsewhere reports whether a range starts inside en and its end is redirected to
// another entry by anime-relations ("Steins;Gate 0 1-24": episode 24 is a special).
func (e *Engine) endsElsewhere(en *entry, eps release.Episodes) bool {
	if e.opts.Relations == nil || en.Episodes <= 0 || eps.First < 1 || eps.First > float64(en.Episodes) {
		return false
	}
	d, _, ok := e.relRedirect(en.ID, int(eps.Last))
	return ok && d != en.ID
}

// spansSequels reports whether a range that starts inside a finished entry ends exactly at
// the end of a later season ("Fate/Zero 1-25" over two 13 + 12 episode entries).
func (e *Engine) spansSequels(en *entry, eps release.Episodes) bool {
	if eps.First < 1 || eps.First > float64(en.Episodes) || eps.Last != math.Trunc(eps.Last) {
		return false
	}
	end := float64(en.Episodes)
	seen := map[int64]bool{en.ID: true}
	for cur := en; cur.Status == "FINISHED" && cur.Episodes > 0 && cur.isEpisodic(); {
		next, _ := e.nextSeason(cur, true)
		if next == nil || seen[next.ID] || next.Episodes <= 0 {
			return false
		}
		seen[next.ID] = true
		end += float64(next.Episodes)
		if end == eps.Last {
			return true
		}
		if end > eps.Last {
			return false
		}
		cur = next
	}
	return false
}

// redirect applies the relation rules of entry id to c's episodes. Both ends of the range
// must land in the same entry. A ".5" episode follows the whole episode before it.
func (e *Engine) redirect(c *cand, id int64) bool {
	if e.opts.Relations == nil || c.eps == nil || c.eps.First < 1 {
		return false
	}
	f, ff := math.Modf(c.eps.First)
	l, lf := math.Modf(c.eps.Last)
	d1, e1, ok1 := e.relRedirect(id, int(f))
	d2, e2, ok2 := e.relRedirect(id, int(l))
	if !ok1 && !ok2 {
		return false
	}
	if !ok1 || !ok2 || d1 != d2 {
		c.notes = append(c.notes, "episode range spans several entries")
		return false
	}
	first, last := float64(e1)+ff, float64(e2)+lf
	if d1 == c.id && first == c.eps.First && last == c.eps.Last {
		return false // self-redirect
	}
	c.id = d1
	c.eps = &release.Episodes{First: first, Last: last}
	c.notes = append(c.notes, "anime-relations redirect")
	return true
}

// reverse applies the anime-relations rules whose destination is en to episodes past its
// end: "Re:Zero - 80" placed in the 4th season is episode 14 by the rule from season 1,
// also when season 1 is not in the catalog. Only one source entry may lead there;
// several make it ambiguous and the episodes stay as they are.
//
// The rule says where the episode goes, not that the name is that show: the placement
// keeps its own confidence (a folder, a title match, or the rule's source title, see
// relationCandidates), less penaltyReverse.
func (e *Engine) reverse(c *cand, en *entry) bool {
	rr, ok := e.opts.Relations.(ReverseRedirector)
	if !ok || c.eps == nil || c.eps.First < 1 {
		return false
	}
	f, ff := math.Modf(c.eps.First)
	l, lf := math.Modf(c.eps.Last)
	firsts, lasts := e.relInto(rr, en.ID, int(f)), e.relInto(rr, en.ID, int(l))
	if len(firsts) == 0 && len(lasts) == 0 {
		return false
	}
	var hits [][2]relations.Hop
	for _, a := range firsts {
		for _, b := range lasts {
			if a.SrcID == b.SrcID {
				hits = append(hits, [2]relations.Hop{a, b})
			}
		}
	}
	switch {
	case len(hits) == 0:
		c.notes = append(c.notes, "episode range spans several anime-relations rules")
		return false
	case len(hits) > 1:
		c.notes = append(c.notes, strconv.Itoa(len(hits))+" anime-relations rules lead into this entry from episode "+
			formatEp(c.eps.First)+"; which one applies cannot be told")
		return false
	}
	h := hits[0]
	eps := release.Episodes{First: float64(h[0].Episode) + ff, Last: float64(h[1].Episode) + lf}
	if !e.inRange(en, &eps) {
		return false
	}
	from := "another entry"
	if h[0].SrcTitle != "" {
		from = h[0].SrcTitle
	}
	c.notes = append(c.notes, "anime-relations: episode "+formatEp(c.eps.First)+" of "+from+
		" is episode "+formatEp(eps.First)+" of this entry")
	c.eps, c.redirected = &eps, true
	c.score -= penaltyReverse
	return true
}

// inRange reports whether eps can exist in en. A ".5" episode counts as the whole episode
// before it.
func (e *Engine) inRange(en *entry, eps *release.Episodes) bool {
	m := en.maxEpisode()
	return m == 0 || math.Floor(eps.Last) <= float64(m)
}

// absolute renumbers eps along the episodic sequel chain of en: an episode past the end
// of a finished entry with a known count continues in the next season.
func (e *Engine) absolute(en *entry, eps release.Episodes) (*entry, release.Episodes, bool) {
	cur := en
	for range 30 {
		if cur.Status != "FINISHED" || cur.Episodes <= 0 || !cur.isEpisodic() {
			return nil, eps, false
		}
		n := float64(cur.Episodes)
		if eps.First <= n {
			return nil, eps, false // the range starts inside cur but does not fit
		}
		next, _ := e.nextSeason(cur, true)
		if next == nil {
			return nil, eps, false
		}
		eps = release.Episodes{First: eps.First - n, Last: eps.Last - n}
		cur = next
		if e.inRange(cur, &eps) {
			return cur, eps, true
		}
	}
	return nil, eps, false
}

func formatEp(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
