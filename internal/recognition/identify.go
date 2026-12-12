// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"math"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Method says how a match was found.
type Method string

// Identification methods, from most to least specific.
const (
	// MethodNone: nothing matched.
	MethodNone Method = "none"
	// MethodMerged: the title plus the episode number matched a title that ends in a
	// number ("Steins;Gate 0", "Mob Psycho 100"); the number is not an episode.
	MethodMerged Method = "merged"
	// MethodExact: the title matched an indexed title exactly after normalisation.
	MethodExact Method = "exact"
	// MethodSeason: the title extended with the parsed season or part ("Title Season 2")
	// matched the sequel's own title.
	MethodSeason Method = "season"
	// MethodSequel: the base title matched and the season or part was reached by following
	// SEQUEL relations, because the sequel's titles carry no season number.
	MethodSequel Method = "sequel"
	// MethodPin: the user pinned the release (by info hash or title prefix) to a series.
	MethodPin Method = "pin"
	// MethodIgnored: an ignore pattern of the user matched; the release must not be used.
	MethodIgnored Method = "ignored"
	// MethodFuzzy: no exact match; the best fuzzy score won. Fuzzy matches stay below the
	// default threshold: they are suggestions until the user confirms them with an alias.
	MethodFuzzy Method = "fuzzy"
	// MethodFolder: the caller placed the name in a series (the library folder a file is
	// in, see IdentifyIn); only the season, part, type and episodes came from the name.
	MethodFolder Method = "folder"
	// MethodContents: a folder name tied between several series; what the folder holds
	// decided (see Settle).
	MethodContents Method = "contents"
	// MethodRelations: the title is the source title of an anime-relations rule whose
	// source is not in the catalog, and the rule moves the episode into a tracked entry
	// ("Re Zero kara Hajimeru Isekai Seikatsu - 80" is the 4th season's episode 14).
	MethodRelations Method = "relations"
)

// Match is the result of identifying a release or folder name.
type Match struct {
	// SeriesID is the series ID of the best candidate, 0 when there is none (negative for an
	// entry outside the catalog that anime-relations names, see Untracked). Check
	// Identified before acting on it.
	SeriesID int64
	// Episodes are the episodes in SeriesID's own numbering (after anime-relations
	// redirection); nil when the name has none and none could be inferred.
	Episodes *release.Episodes
	// Confidence is in [0, 1].
	Confidence float64
	Method     Method
	// Title is the indexed title that matched.
	Title string
	// Redirected is true when the episode numbers were moved to another entry or renumbered.
	Redirected bool
	// Ignored is true when a user ignore pattern matched. SeriesID is set only for a
	// per-series pattern. Ignored matches are never Identified.
	Ignored bool
	// Identified is Confidence >= the engine's threshold. Only identified matches may be
	// downloaded automatically.
	Identified bool
	// Notes explain penalties and decisions, for the UI and dry runs.
	Notes []string
	// Alternatives are the other candidates, best first.
	Alternatives []Candidate
	// Tied are the series that tied for the match (SeriesID first) when nothing but the
	// tie kept it below the threshold: several entries share the title ("Love is War" and
	// "Love is War?" after normalisation). Nil otherwise. Settle can tell them apart with
	// what a library folder holds.
	Tied []int64
}

// Candidate is a series that was considered.
type Candidate struct {
	SeriesID   int64
	Confidence float64
	Method     Method
	Title      string
}

// Confidence model. An exact match starts at its title kind's score; the checks in
// resolve and the tie rules in decide move it from there. The values are tuned on the
// golden corpus (testdata/releases against testdata/catalog), see DESIGN §2.3.
const (
	scoreUser, scoreMain, scoreSynonym, scoreFolder = 1.0, 0.97, 0.95, 0.92

	scoreDerived      = 0.88 // a franchise prefix or subtitle ("Mushoku Tensei" of "Mushoku Tensei: ...") ...
	scoreDerivedBoth  = 0.85 // ... on both sides, each corroborated (see queryTitles)
	scoreDerivedWeak  = 0.75 // ... uncorroborated: a suggestion, below the default threshold even with bonuses
	scoreSequel       = 0.9  // season or part reached through a clean SEQUEL chain
	scoreSequelUnsure = 0.7  // ... through a chain that branched
	scoreRelations    = 0.97 // the title is the source title of an anime-relations rule (see relationCandidates)

	penaltyFullLevel = 0.05 // matched only after stripping trailing brackets ("Title (2019)")
	penaltyAltTitle  = 0.03 // matched an alternative title from the name, not the primary one
	penaltyAltOnly   = 0.2  // ... and the primary title matched nothing
	penaltyMerged    = 0.02

	penaltySeasonMissing = 0.35 // the name gives a season or part the catalog does not have
	penaltyLongRunning   = 0.05 // ... but the episode fits a long-running single entry
	penaltySeasonOwn     = 0.1  // ... but the title names a later entry by its subtitle
	penaltyOutOfRange    = 0.35 // the episode does not exist (yet) in the matched entry
	penaltyAbsolute      = 0.05 // episodes renumbered along the sequel chain (heuristic)
	penaltyReverse       = 0.05 // episodes in an earlier entry's numbering, moved by a rule into this entry
	penaltySpans         = 0.1  // a batch that runs on into the following seasons
	penaltySpecialRange  = 0.1  // a special numbered past the special entry's count
	penaltyUntracked     = 0.3  // redirected to an entry that is not in the catalog
	penaltyUnreleased    = 0.2  // the entry has not started airing
	penaltyType          = 0.25 // the name says movie/OVA/special, the entry is something else
	penaltyBatchSingle   = 0.1  // a batch, but the entry has a single episode
	penaltySeasonFormat  = 0.2  // the name states a season, the entry is not a TV-like series
	penaltyYear          = 0.2  // the name's year is more than one off
	penaltyEpisodeTitle  = 0.2  // an episode title that matched nothing, and no episode number
	penaltyMinimalOnly   = 0.03 // only punctuation told the winner from the runner-up
	bonusYear            = 0.02
	bonusType            = 0.02

	disqualifiedCap = 0.75 // the most a candidate that failed a check can reach
	ambiguityMargin = 0.03 // candidates closer than this are a tie
	ambiguousCap    = 0.7  // confidence of an unresolved tie

	fuzzyScale     = 0.8  // fuzzy confidence = similarity × fuzzyScale
	fuzzyShortlist = 40   // titles scored in full per query title
	fuzzyMinDice   = 0.25 // trigram prefilter

	longRunningEpisodes = 100 // an entry this long is "long-running"
	longRunningMinEp    = 50  // ... and an episode from here on is absolute numbering
)

func kindScore(rank int) float64 {
	switch rank {
	case 0:
		return scoreUser
	case 1:
		return scoreMain
	case 2:
		return scoreSynonym
	}
	return scoreFolder
}

// cand is a candidate during identification.
type cand struct {
	id         int64
	method     Method
	title      string
	rank       int
	score      float64
	minimal    bool // equal at the minimal level
	full       bool // only the full-level key matched
	derived    bool // matched through a franchise prefix or subtitle
	alt        bool // matched through an alternative title from the name
	real       bool // the name's title equals a real title of the entry
	disq       bool // a check failed: the candidate can at best be suggested (disqualifiedCap)
	eps        *release.Episodes
	numberUsed bool // the parsed episode number is part of the matched title
	specific   bool // the matched title carries the type or episode title ("Title OVA")
	redirected bool
	notes      []string
}

// qtitle is one title from the name at every level.
type qtitle struct {
	text    string
	f       forms
	alt     bool    // an alternative title from the name
	pen     float64 // penalty for where in the name the title came from
	derived bool    // a part of a "Franchise - Subtitle" title from the name
}

// IdentifyName parses a release or file name and identifies it.
func (e *Engine) IdentifyName(name string) Match {
	return e.IdentifyRelease(name, "")
}

// IdentifyTitle identifies a bare title such as a library folder name. Nothing is parsed
// out of it, so numbers at the end stay part of the title.
func (e *Engine) IdentifyTitle(title string) Match {
	return e.Identify(release.Info{Title: title, Version: 1})
}

// Identify finds the series and episodes a parsed release belongs to, honouring title
// prefix pins. Use IdentifyRelease for info hash pins and ignore patterns, which need the
// release name.
func (e *Engine) Identify(info release.Info) Match {
	if m := e.prefixPinned(e.overrides(), &info); m != nil {
		return *m
	}
	return e.identify(&info)
}

// identify runs the identification pipeline.
//
// The pipeline (DESIGN §2.3): exact lookups of the title, its alternatives and their
// type, merged "title + episode" and season/part extensions, by title kind; then
// validation and anime-relations redirection of the episodes; and fuzzy scoring when no
// exact candidate exists. Ties and failed checks lower the confidence; a match below the
// threshold is not Identified.
func (e *Engine) identify(infop *release.Info) Match {
	info := *infop
	e.mu.RLock()
	defer e.mu.RUnlock()

	qs, derived, corroborated := e.queryTitles(&info)
	var cs []*cand
	for _, q := range qs {
		cs = e.exactCandidates(&info, q, corroborated, cs)
	}
	if !fromPrimary(cs) {
		// Only an alternative title matched: names carry wrong or loose alternatives
		// ("The Fire Hunter ... (Hunter x Hunter (2011))"), so this is a suggestion
		// unless another part of the name agrees.
		for _, c := range cs {
			if !corroborated[c.id] {
				c.score -= penaltyAltOnly
				c.disq = true
				c.notes = append(c.notes, "only an alternative title in the name matched")
			}
		}
	}
	if len(cs) == 0 || !e.anyAbove(cs, &info) {
		for _, q := range derived {
			cs = e.exactCandidates(&info, q, corroborated, cs)
		}
	}
	if len(cs) == 0 || !e.anyAbove(cs, &info) {
		for _, c := range e.prefixCandidates(&info, qs) {
			cs = addCand(cs, c)
		}
	}
	if len(cs) == 0 || !e.anyAbove(cs, &info) {
		for _, c := range e.relationCandidates(&info, qs) {
			cs = addCand(cs, c)
		}
	}
	if len(cs) == 0 {
		cs = e.fuzzyCandidates(&info, qs)
	}
	for _, c := range cs {
		e.resolve(c, &info)
	}
	return e.decide(cs)
}

// queryTitles collects the titles to look up: the primary title, the alternatives, and
// the parts of "Franchise - Subtitle" names. corroborated holds the series that two parts
// of the name agree on: both halves of one name, or parts of two different names, with at
// least one of them matching a real (not generated) title.
func (e *Engine) queryTitles(info *release.Info) (qs, derived []qtitle, corroborated map[int64]bool) {
	corroborated = map[int64]bool{}
	agree := map[int64]map[int]map[string]bool{} // series -> name -> parts of it that match the series specifically
	// realHits maps the series f matches to whether it matched a specific title: a real
	// one, a subtitle, or a franchise prefix that names only this series.
	realHits := func(f forms) map[int64]bool {
		out := map[int64]bool{}
		hits := e.exact(f)
		for _, h := range hits {
			out[h.id] = out[h.id] || !h.title.derived || h.title.suffix || len(hits) == 1
		}
		return out
	}
	var name int
	note := func(id int64, key string) {
		if agree[id] == nil {
			agree[id] = map[int]map[string]bool{}
		}
		if agree[id][name] == nil {
			agree[id][name] = map[string]bool{}
		}
		agree[id][name][key] = true
	}
	add := func(text string, alt bool, pen float64) {
		name++
		qf := normalizeForms(text)
		qs = append(qs, qtitle{text: text, f: qf, alt: alt, pen: pen})
		for id, real := range realHits(qf) {
			if real {
				note(id, qf.lookup)
			}
		}
		for _, sp := range subtitleSplits(text) {
			pf, xf := normalizeForms(sp.prefix), normalizeForms(sp.suffix)
			derived = append(derived, qtitle{text: sp.prefix, f: pf, alt: alt, pen: pen, derived: true},
				qtitle{text: sp.suffix, f: xf, alt: alt, pen: pen, derived: true})
			ph, xh := realHits(pf), realHits(xf)
			for id, real := range ph {
				if xreal, ok := xh[id]; ok && (real || xreal) {
					corroborated[id] = true
				}
			}
			for id, real := range ph {
				if real {
					note(id, pf.lookup)
				}
			}
			for id, real := range xh {
				if real {
					note(id, xf.lookup)
				}
			}
		}
	}
	if info.Title != "" {
		add(info.Title, false, 0)
		if t, ok := strings.CutSuffix(info.Title, " I"); ok && t != "" {
			add(t, false, 0) // "Infinity Castle I": a first part, which normalisation leaves alone
		}
	}
	for _, a := range info.AltTitles {
		add(a, true, penaltyAltTitle)
		if parts := strings.Split(a, ", "); len(parts) > 1 {
			// "Kaijuu 8 Gou: Narumi no Heijitsu, 8-gou, Narumi's Week at Work": the parser
			// joins a bracket's "|"-separated names with commas. Only parts that read as a
			// title of their own (three words or more) are tried.
			for _, part := range parts {
				if len(strings.Fields(part)) >= 3 {
					add(part, true, 2*penaltyAltTitle)
				}
			}
		}
	}
	for id, names := range agree {
		if namesDiffer(names) {
			corroborated[id] = true
		}
	}
	return qs, derived, corroborated
}

// namesDiffer reports whether two different names in the release matched with different
// texts ("The Labyrinth of Grisaia" and "Grisaia no Meikyuu"), not the same text twice.
func namesDiffer(names map[int]map[string]bool) bool {
	seen := map[string]int{}
	for n, keys := range names {
		for k := range keys {
			for k2, n2 := range seen {
				if n2 != n && k2 != k {
					return true
				}
			}
			seen[k] = n
		}
	}
	return false
}

// fromPrimary reports whether a candidate came from the primary title (or nothing matched).
func fromPrimary(cs []*cand) bool {
	if len(cs) == 0 {
		return true
	}
	for _, c := range cs {
		if !c.alt {
			return true
		}
	}
	return false
}

// anyAbove reports whether a candidate reaches the threshold once resolved. It resolves
// copies, so the candidates stay untouched.
func (e *Engine) anyAbove(cs []*cand, info *release.Info) bool {
	for _, c := range cs {
		cp := *c
		cp.notes = nil
		e.resolve(&cp, info)
		if cp.score >= e.opts.Threshold {
			return true
		}
	}
	return false
}

// decide picks the winner, applies the tie rules and builds the Match.
func (e *Engine) decide(cs []*cand) Match {
	// Candidates that ended up in the same entry merge.
	merged := cs[:0]
	for _, c := range cs {
		dup := false
		for i, o := range merged {
			if o.id == c.id {
				if c.score > o.score {
					merged[i] = c
				}
				dup = true
				break
			}
		}
		if !dup {
			merged = append(merged, c)
		}
	}
	cs = merged
	if len(cs) == 0 {
		return Match{Method: MethodNone}
	}
	for _, c := range cs {
		if c.disq {
			// However many bonuses it collected, a candidate that failed a check is only
			// a suggestion.
			c.score = min(c.score, disqualifiedCap)
		}
	}
	sort.SliceStable(cs, func(i, k int) bool {
		a, b := cs[i], cs[k]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.minimal != b.minimal {
			return a.minimal
		}
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		return a.id < b.id
	})
	best := cs[0]
	conf := best.score
	notes := best.notes
	var tied []int64
	if len(cs) > 1 && cs[1].score > best.score-ambiguityMargin {
		if best.minimal && !cs[1].minimal && !best.full && !cs[1].full {
			// Only punctuation tells them apart ("Maou-sama!!" vs "Maou-sama!"), but it does.
			conf -= penaltyMinimalOnly
			notes = append(notes, "told apart from another series by punctuation only")
		} else {
			conf = min(conf, ambiguousCap)
			notes = append(notes, "tied with another series")
			if best.score >= e.opts.Threshold {
				for _, c := range cs {
					if c.score > best.score-ambiguityMargin && e.series[c.id] != nil {
						tied = append(tied, c.id)
					}
				}
			}
		}
	}
	conf = math.Max(0, math.Min(1, conf))
	m := Match{
		SeriesID: best.id, Episodes: best.eps, Confidence: conf, Method: best.method,
		Title: best.title, Redirected: best.redirected, Notes: notes,
	}
	if len(tied) > 1 {
		m.Tied = tied
	}
	m.Identified = conf >= e.opts.Threshold && e.series[best.id] != nil
	for _, c := range cs[1:] {
		m.Alternatives = append(m.Alternatives, Candidate{
			SeriesID: c.id, Confidence: math.Max(0, math.Min(1, c.score)), Method: c.method, Title: c.title,
		})
	}
	return m
}
