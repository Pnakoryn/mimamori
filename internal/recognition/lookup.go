// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Candidate generation: exact lookups and their variants, season and part extension,
// whole-word title prefixes and fuzzy scoring.

// complete reports whether every PARENT and PREQUEL of en is in the catalog. A franchise
// prefix that names such an entry cannot really mean a missing main series ("Comet
// Lucifer" naming the side story "Comet Lucifer: Garden Indigo" while the TV series is not
// tracked).
func (e *Engine) complete(en *entry) bool {
	for _, ids := range [][]int64{en.Parents, en.Prequels} {
		for _, id := range ids {
			if e.series[id] == nil {
				return false
			}
		}
	}
	return true
}

// uniqueDerived reports whether a generated title is safe on its own:
//   - a subtitle ("Akaza Sairai" of "Kimetsu no Yaiba: Mugenjou-hen Movie 1 - Akaza Sairai")
//     that is long and names exactly one entry, or
//   - a franchise prefix ("Yuusha Kei ni Shosu" of "Yuusha Kei ni Shosu: Choubatsu ...")
//     that is no other entry's real title and names exactly one aired TV series, whose
//     prequels and parents are all in the catalog.
func (e *Engine) uniqueDerived(h hit) bool {
	t := h.title
	if !t.derived {
		return false
	}
	ps := e.lookup[t.f.lookup]
	if t.suffix {
		if len([]rune(t.f.lookup)) < minUniqueSuffix {
			return false
		}
		for _, p := range ps {
			if p.series != h.id {
				return false
			}
		}
		return true
	}
	en := e.series[h.id]
	if !isTV(en) || !e.complete(en) {
		return false
	}
	for _, p := range ps {
		if p.series == h.id {
			continue
		}
		other := e.series[p.series]
		if !other.titles[p.title].derived || isTV(other) {
			return false
		}
	}
	return true
}

// isTV reports an aired (or airing) TV series.
func isTV(en *entry) bool {
	return (en.Format == "TV" || en.Format == "TV_SHORT") && en.Status != "NOT_YET_RELEASED"
}

// minUniqueSuffix is the shortest lookup key a subtitle needs to count as specific.
const minUniqueSuffix = 8

// hit is one exact index hit.
type hit struct {
	id      int64
	title   *indexedTitle
	full    bool // only the full-level key matched
	minimal bool
}

// exact returns the best hit per series for f, lookup level first, then full level.
func (e *Engine) exact(f forms) []hit {
	if f.lookup == "" {
		return nil
	}
	var out []hit
	seen := map[int64]int{}
	addAll := func(ps []posting, full bool) {
		for _, p := range ps {
			en := e.series[p.series]
			t := &en.titles[p.title]
			h := hit{id: p.series, title: t, full: full, minimal: t.f.minimal == f.minimal}
			if i, ok := seen[p.series]; ok {
				if better(h, out[i]) {
					out[i] = h
				}
				continue
			}
			seen[p.series] = len(out)
			out = append(out, h)
		}
	}
	addAll(e.lookup[f.lookup], false)
	addAll(e.full[f.full], true)
	return out
}

func better(a, b hit) bool {
	if sa, sb := a.score(), b.score(); sa != sb {
		return sa > sb
	}
	return a.minimal && !b.minimal
}

func (h hit) score() float64 {
	s := kindScore(kindRank(h.title.kind))
	if h.title.derived {
		s = scoreDerivedWeak
	}
	if h.full {
		s -= penaltyFullLevel
	}
	return s
}

// addCand adds or improves the candidate for c.id.
func addCand(cs []*cand, c *cand) []*cand {
	for i, o := range cs {
		if o.id == c.id {
			alt := o.alt && c.alt // the primary title matched this series too
			if c.score > o.score {
				cs[i] = c
			}
			cs[i].alt = alt
			return cs
		}
	}
	return append(cs, c)
}

// exactCandidates runs the exact lookups for one title from the name.
func (e *Engine) exactCandidates(info *release.Info, q qtitle, corroborated map[int64]bool, cs []*cand) []*cand {
	newCand := func(h hit, method Method) *cand {
		s := h.score()
		safe := corroborated[h.id] || e.uniqueDerived(h)
		switch {
		case q.derived && !safe:
			s = min(s, scoreDerivedWeak)
		case q.derived && h.title.derived:
			s = scoreDerivedBoth
		case q.derived:
			s = min(s, scoreDerived)
		case h.title.derived && safe:
			s = scoreDerived
		}
		s -= q.pen
		return &cand{id: h.id, method: method, title: h.title.text, rank: kindRank(h.title.kind),
			score: s, minimal: h.minimal && !q.derived, full: h.full, derived: q.derived || h.title.derived,
			alt: q.alt, real: !q.derived && !h.title.derived && !h.title.year, disq: s <= scoreDerivedWeak}
	}
	lookup := func(text string) []hit { return e.exact(normalizeForms(text)) }

	base := e.exact(q.f)
	var yearHits []hit
	if info.Year > 0 {
		for _, h := range lookup(q.text + " (" + strconv.Itoa(info.Year) + ")") {
			if !h.full {
				yearHits = append(yearHits, h)
			}
		}
	}
	ep, single := singleEpisode(info)

	// 1. The title plus the episode title ("Kaiju No. 8" + "Hoshina's Day Off") names a
	// special or film directly.
	if info.EpisodeTitle != "" {
		found := false
		for _, h := range lookup(q.text + " " + info.EpisodeTitle) {
			c := newCand(h, MethodExact)
			c.specific, c.real = true, false
			cs = addCand(cs, c)
			found = true
		}
		if found {
			return cs
		}
	}

	// 2. The title plus the release type ("Title OVA", "Title Season 3 Specials",
	// "Title Movie 1") is the most specific name there is.
	found := false
	for _, v := range typeVariants(q.text, info, ep, single) {
		for _, h := range lookup(v.text) {
			c := newCand(h, MethodExact)
			c.numberUsed, c.specific, c.real = v.usesEpisode, true, false
			if v.usesEpisode && c.derived {
				c.score, c.disq = max(c.score, scoreDerived-q.pen), false // "Title Movie 1" names the entry
			}
			if v.seasonless {
				c.score -= penaltySeasonMissing
				c.disq = true
				c.notes = append(c.notes, "matched without the season the name gives")
			}
			cs = addCand(cs, c)
			found = true
		}
		if found {
			return cs
		}
	}

	// 3. Merged title + episode, for titles that end in a number. A name that states a
	// season or part keeps its number apart from the title ("SPY x FAMILY Season 3 - 02"
	// is not "SPY x FAMILY 2"): merging would read the episode as the sequel number.
	if single && !q.alt && !q.derived && info.Season == 0 && info.Part == 0 {
		for _, h := range lookup(q.text + " " + strconv.Itoa(ep)) {
			c := newCand(h, MethodMerged)
			c.score -= penaltyMerged
			if len(e.series[h.id].Prequels) > 0 {
				// The title's number counts the seasons ("SPY x FAMILY - 02" against
				// "SPY x FAMILY Season 2"): the number is more likely season 1's episode.
				c.score -= penaltySeasonMissing
				c.disq = true
				c.notes = append(c.notes, "the number may be an episode of an earlier season")
			}
			if len(base) > 0 {
				// The plain title matched too: the number is more likely an episode.
				// Keep the merged reading as a fallback for when validation rejects it.
				c.score -= 0.1
			}
			c.numberUsed = true
			cs = addCand(cs, c)
		}
	}

	// 4. Season and part.
	if info.Season > 1 || info.Part > 1 {
		return e.seasonCandidates(info, q, base, yearHits, newCand, cs)
	}

	// 5. Plain title, plus the "Title (Year)" alternative. A film's name may carry the
	// word "Movie" that its catalog title does not ("Kimetsu no Yaiba Movie Infinity Castle").
	for _, h := range base {
		cs = addCand(cs, newCand(h, MethodExact))
	}
	if info.Type == release.TypeMovie && len(base) == 0 {
		if t := reMovieWord.ReplaceAllString(q.text, " "); t != q.text {
			for _, h := range lookup(t) {
				cs = addCand(cs, newCand(h, MethodExact))
			}
		}
	}
	for _, h := range yearHits {
		c := newCand(h, MethodExact)
		c.score += bonusYear
		cs = addCand(cs, c)
	}
	return cs
}

// seasonCandidates handles a name with a season > 1 or a part > 1: first the title
// extended with the season/part, then the base title's SEQUEL chain.
func (e *Engine) seasonCandidates(info *release.Info, q qtitle, base, yearHits []hit,
	newCand func(hit, Method) *cand, cs []*cand) []*cand {
	season, part := info.Season, info.Part
	for _, v := range seasonVariants(q.text, season, part) {
		hits := e.exact(normalizeForms(v.text))
		if part <= 1 {
			hits = e.dropContinuations(hits)
		}
		for _, h := range hits {
			c := newCand(h, MethodSeason)
			if part <= 1 && e.laterPartOf(e.series[h.id], normalizeForms(v.text).lookup) {
				// "Shingeki no Kyojin S3, Part 1" against "Shingeki no Kyojin Season 3
				// Part 2", found through its synonym "... Season 3 (2019)": without a
				// part, the name means the season's first part.
				c.score -= penaltySeasonMissing
				c.disq = true
				c.notes = append(c.notes, h.title.text+" is a later part of the season")
			}
			if c.derived && e.complete(e.series[h.id]) {
				// A franchise prefix that carries the season ("Mushoku Tensei III") is
				// corroborated by it.
				c.score, c.disq = max(c.score, scoreDerived-q.pen), false
			}
			if part > 1 && !v.withPart {
				// "Title Season 2" matched; the part is a later cour of that entry.
				target, sure, ok := e.partEntry(e.series[h.id], part)
				switch {
				case !ok:
					c.score -= penaltySeasonMissing
					c.disq = true
					c.notes = append(c.notes, "the catalog has no part "+strconv.Itoa(part)+" of "+h.title.text)
				case !sure:
					c.id, c.score = target.ID, min(c.score, scoreSequelUnsure)
				default:
					c.id = target.ID
				}
			}
			cs = addCand(cs, c)
		}
		if len(hits) > 0 {
			return cs // the most specific variant that matches wins
		}
	}
	bases := append(append([]hit(nil), base...), yearHits...)
	if season > 1 {
		bases = e.firstPerFranchise(bases)
	}
	for _, h := range bases {
		en := e.series[h.id]
		target, sure, ok := e.seasonEntry(en, season, part)
		switch {
		case ok && target.ID == h.id:
			cs = addCand(cs, newCand(h, MethodExact))
		case ok:
			c := newCand(h, MethodSequel)
			if c.derived && en.isEpisodic() && len(en.Prequels) == 0 && e.complete(en) {
				// The prefix names the first season of a SEQUEL chain that reaches the
				// season: the structure corroborates it.
				c.score, c.disq = max(c.score, scoreDerived-q.pen), false
			}
			c.id, c.score = target.ID, min(c.score, scoreSequel)
			if !sure {
				c.score = min(c.score, scoreSequelUnsure)
			}
			c.notes = append(c.notes, "season reached through SEQUEL relations from "+h.title.text)
			cs = addCand(cs, c)
		case e.longRunning(en, info.Episodes):
			c := newCand(h, MethodExact)
			c.score -= penaltyLongRunning
			c.notes = append(c.notes, "long-running entry: the season number is the group's own split")
			cs = addCand(cs, c)
		case h.id != e.root(en).ID && len(subtitleSplits(h.title.text)) > 0 && !h.title.derived:
			// The title names a later entry by its subtitle ("Gintama.: Shirogane no
			// Tamashii-hen" as "Gintama S10"): the season number is the group's own.
			c := newCand(h, MethodExact)
			c.score -= penaltySeasonOwn
			c.notes = append(c.notes, "the title names this entry; the season number is the group's own")
			cs = addCand(cs, c)
		default:
			c := newCand(h, MethodExact)
			c.score -= penaltySeasonMissing
			c.disq = true
			c.notes = append(c.notes, "the name gives a season or part the catalog does not have for this title")
			cs = addCand(cs, c)
		}
	}
	return cs
}

// dropContinuations removes hits that are a later part of another hit ("Mushoku Tensei II
// Part 2" next to "Mushoku Tensei II" for "Mushoku Tensei S2"): without a part, the name
// means the season's first entry.
func (e *Engine) dropContinuations(hits []hit) []hit {
	if len(hits) < 2 {
		return hits
	}
	ids := map[int64]bool{}
	for _, h := range hits {
		ids[h.id] = true
	}
	out := hits[:0:0]
	for _, h := range hits {
		en, cont := e.series[h.id], false
		for _, p := range en.Prequels {
			if pe := e.series[p]; pe != nil && ids[p] && e.isContinuation(en, pe) {
				cont = true
			}
		}
		if !cont {
			out = append(out, h)
		}
	}
	return out
}

// firstPerFranchise keeps, of several hits in one franchise (a franchise prefix such as
// "Kaguya-sama wa Kokurasetai" names every entry), the one closest to the franchise's
// first entry: season numbers in a name count from there.
func (e *Engine) firstPerFranchise(hits []hit) []hit {
	type pick struct {
		i, depth int
	}
	best := map[int64]pick{}
	var order []int64
	for i, h := range hits {
		en := e.series[h.id]
		root, depth := e.rootDepth(en)
		if !en.isEpisodic() {
			depth += 1000 // films and OVAs never start a season count
		}
		b, ok := best[root.ID]
		if !ok {
			order = append(order, root.ID)
		}
		if !ok || depth < b.depth || (depth == b.depth && better(h, hits[b.i])) {
			best[root.ID] = pick{i, depth}
		}
	}
	out := make([]hit, 0, len(order))
	for _, r := range order {
		out = append(out, hits[best[r].i])
	}
	return out
}

var reMovieWord = regexp.MustCompile(`(?i)\b(?:the movie|movie|gekijouban|gekijou-ban)\b`)

// prefixCandidates matches a title that is the start of a longer catalog title, word by
// word ("Lv2 Kara Cheat" of "Lv2 Kara Cheat datta Moto Yuusha Kouho no Mattari Isekai
// Life"). Only a single aired TV series whose prequels and parents are tracked qualifies;
// anything else is left to fuzzy matching. A season or part in the name is counted from
// that series, as for any other base title.
func (e *Engine) prefixCandidates(info *release.Info, qs []qtitle) []*cand {
	var cs []*cand
	for _, q := range qs {
		if q.alt || len(strings.Fields(q.f.trigrams)) < 2 || len([]rune(q.f.lookup)) < minPrefixLen {
			continue
		}
		var found *entry
		var title string
		unique := true
		for _, en := range e.series {
			if !isTV(en) {
				continue
			}
			for _, t := range en.titles {
				rest, ok := strings.CutPrefix(t.f.trigrams, q.f.trigrams+" ")
				if t.derived || t.year || !ok || !subtitleLike(rest) {
					continue
				}
				if found != nil && found.ID != en.ID {
					unique = false
				}
				found, title = en, t.text
			}
		}
		if found == nil || !unique || !e.complete(found) {
			continue
		}
		c := &cand{id: found.ID, method: MethodExact, title: title, rank: 3,
			score: scoreDerived, derived: true,
			notes: []string{"the name is the start of the title " + title}}
		if info.Season > 1 || info.Part > 1 {
			target, sure, ok := e.seasonEntry(found, info.Season, info.Part)
			if !ok {
				continue // the season the name gives is not in the catalog
			}
			if target.ID != found.ID {
				c.id, c.method = target.ID, MethodSequel
				c.score = min(c.score, scoreSequel)
				if !sure {
					c.score = min(c.score, scoreSequelUnsure)
				}
				c.notes = append(c.notes, "season reached through SEQUEL relations from "+title)
			}
		}
		cs = addCand(cs, c)
	}
	return cs
}

// relationCandidates matches the name's title against the source titles of the
// anime-relations rules that lead into tracked entries, for names that number on from an
// entry the catalog does not have: only the 4th season of Re:Zero is listed, and
// "Re Zero kara Hajimeru Isekai Seikatsu - 80" is season 1's title with an episode the
// rule from season 1 moves to the 4th season. The source must be untracked (a tracked
// one matches by its own titles and is redirected forward). The candidate is the
// destination; resolve renumbers its episodes (see reverse), which also rejects it when
// several rules lead there.
func (e *Engine) relationCandidates(info *release.Info, qs []qtitle) []*cand {
	rr, ok := e.opts.Relations.(ReverseRedirector)
	if !ok || info.Episodes == nil || info.Episodes.First < 1 || info.Season > 1 || info.Part > 1 {
		return nil // a name that states a later season or part does not number on
	}
	ep := int(info.Episodes.First)
	var cs []*cand
	for _, en := range e.series {
		for _, h := range e.relInto(rr, en.ID, ep) {
			if h.SrcTitle == "" || e.series[int64(h.SrcID)] != nil {
				continue
			}
			key := Normalize(h.SrcTitle, LevelLookup)
			for _, q := range qs {
				if q.derived || q.f.lookup != key {
					continue
				}
				cs = addCand(cs, &cand{id: en.ID, method: MethodRelations, title: h.SrcTitle, rank: kindRank(""),
					score: scoreRelations - q.pen, alt: q.alt,
					notes: []string{"the name is the title of an earlier entry that anime-relations continues here"}})
				break
			}
		}
	}
	return cs
}

// subtitleLike reports whether the rest of a title after a prefix reads as a subtitle
// (two words or more, not starting with a number), not as a sequel marker ("0", "2nd",
// "Cour 2", "Season 2").
func subtitleLike(rest string) bool {
	w := strings.Fields(rest)
	if len(w) < 2 || unicode.IsDigit([]rune(w[0])[0]) {
		return false
	}
	switch w[0] {
	case "season", "series", "part", "cour":
		return !unicode.IsDigit([]rune(w[1])[0])
	}
	return true
}

// minPrefixLen is the shortest lookup key a title prefix match needs.
const minPrefixLen = 8

// longRunning reports whether eps (absolute numbers) fit a long-running entry that AniList
// keeps as one, while groups split it into seasons ("Case Closed S25E1216").
func (e *Engine) longRunning(en *entry, eps *release.Episodes) bool {
	if eps == nil || eps.Last < longRunningMinEp {
		return false
	}
	m := en.maxEpisode()
	return max(m, en.Episodes) >= longRunningEpisodes && (m == 0 || eps.Last <= float64(m))
}

// singleEpisode returns the episode number of a single-episode release with a whole number.
func singleEpisode(info *release.Info) (int, bool) {
	e := info.Episodes
	if e == nil || !e.Single() || e.First < 0 || e.First != math.Trunc(e.First) {
		return 0, false
	}
	return int(e.First), true
}

// fractional reports whether the release is a ".5" episode (a recap or special that
// belongs to the TV entry).
func fractional(info *release.Info) bool {
	e := info.Episodes
	return e != nil && (e.First != math.Trunc(e.First) || e.Last != math.Trunc(e.Last))
}

type variant struct {
	text        string
	withPart    bool
	usesEpisode bool
	seasonless  bool // the name gives a season the variant leaves out
}

func seasonVariants(title string, season, part int) []variant {
	var out []variant
	s, p := strconv.Itoa(season), strconv.Itoa(part)
	if season > 1 {
		if part > 1 {
			out = append(out, variant{text: title + " season " + s + " part " + p, withPart: true},
				variant{text: title + " season " + s + " cour " + p, withPart: true})
		}
		out = append(out, variant{text: title + " season " + s})
	} else if part > 1 {
		out = append(out, variant{text: title + " part " + p, withPart: true},
			variant{text: title + " cour " + p, withPart: true})
	}
	return out
}

// typeVariants are the title extended with the release type, most specific first.
func typeVariants(title string, info *release.Info, ep int, single bool) []variant {
	var words []string
	switch info.Type {
	case release.TypeMovie:
		words = []string{"movie", "the movie", "gekijouban", "chapter"}
	case release.TypeOVA:
		words = []string{"ova", "oad"}
	case release.TypeSpecial:
		if fractional(info) {
			return nil
		}
		words = []string{"specials", "special", "recap"}
	case release.TypeONA:
		words = []string{"ona"}
	default:
		return nil
	}
	var out []variant
	stems := []string{title}
	if info.Season > 1 {
		stems = []string{title + " season " + strconv.Itoa(info.Season), title}
	}
	for i, stem := range stems {
		seasonless := info.Season > 1 && i == 1
		for _, w := range words {
			if info.Part > 0 {
				out = append(out, variant{text: stem + " " + w + " part " + strconv.Itoa(info.Part), seasonless: seasonless})
			}
			if single {
				out = append(out, variant{text: stem + " " + w + " " + strconv.Itoa(ep), usesEpisode: true, seasonless: seasonless})
			}
			out = append(out, variant{text: stem + " " + w, seasonless: seasonless})
		}
	}
	return out
}

// fuzzyCandidates scores the query titles against the trigram-prefiltered index.
func (e *Engine) fuzzyCandidates(info *release.Info, qs []qtitle) []*cand {
	type best struct {
		sim   float64
		title *indexedTitle
	}
	bests := map[int64]best{}
	counts := map[gramRef]int{}
	for _, q := range qs {
		grams := Trigrams(q.f.trigrams)
		if len(grams) == 0 {
			continue
		}
		clear(counts)
		for _, g := range grams {
			for _, r := range e.grams[g] {
				counts[r]++
			}
		}
		type scored struct {
			ref  gramRef
			dice float64
		}
		short := make([]scored, 0, len(counts))
		for r, n := range counts {
			t := &e.series[r.series].titles[r.title]
			if d := 2 * float64(n) / float64(len(grams)+len(t.grams)); d >= fuzzyMinDice {
				short = append(short, scored{r, d})
			}
		}
		sort.Slice(short, func(i, k int) bool {
			if short[i].dice != short[k].dice {
				return short[i].dice > short[k].dice
			}
			if short[i].ref.series != short[k].ref.series {
				return short[i].ref.series < short[k].ref.series
			}
			return short[i].ref.title < short[k].ref.title
		})
		if len(short) > fuzzyShortlist {
			short = short[:fuzzyShortlist]
		}
		for _, s := range short {
			t := &e.series[s.ref.series].titles[s.ref.title]
			sim := Similarity(q.f.lookup, t.f.lookup, q.f.trigrams, t.f.trigrams)
			if q.alt {
				sim -= penaltyAltTitle
			}
			if b, ok := bests[s.ref.series]; !ok || sim > b.sim {
				bests[s.ref.series] = best{sim, t}
			}
		}
	}
	var cs []*cand
	for id, b := range bests {
		c := &cand{id: id, method: MethodFuzzy, title: b.title.text, rank: kindRank(b.title.kind),
			score: fuzzyScale * max(0, b.sim), disq: true}
		if info.Season > 1 || info.Part > 1 {
			target, _, ok := e.seasonEntry(e.series[id], info.Season, info.Part)
			if ok {
				c.id = target.ID
			} else {
				c.score -= penaltySeasonMissing
				c.disq = true
			}
		}
		cs = addCand(cs, c)
	}
	sort.Slice(cs, func(i, k int) bool { return cs[i].id < cs[k].id })
	return cs
}
