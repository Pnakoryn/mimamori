// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// DefaultThreshold is the confidence a match needs to count as identified. Below it a
// release is "unidentified" and is never downloaded automatically.
const DefaultThreshold = 0.8

// Redirector maps an episode of one AniList entry to the entry and episode it belongs to
// (anime-relations). *relations.Table and *relations.Manager implement it. It speaks
// AniList IDs; the engine translates them from and to series IDs (see Series.IDs).
type Redirector interface {
	Redirect(anilistID, episode int) (destID, destEpisode int, ok bool)
}

// ReverseRedirector is a Redirector that also lists the rules leading into an entry, for
// names already placed in an entry whose episode is in another entry's numbering
// (*relations.Table and *relations.Manager implement it).
type ReverseRedirector interface {
	Into(destID, episode int) []relations.Hop
}

// Options configure an Engine.
type Options struct {
	// Threshold is the minimum confidence of an identified match; 0 means DefaultThreshold.
	Threshold float64
	// Relations redirects continuous or absolute episode numbers. Nil disables it.
	Relations Redirector
}

// Engine identifies releases and folder names against an in-memory title index of the
// catalog. It is safe for concurrent use; Upsert and Remove update the index in place.
type Engine struct {
	opts Options

	mu     sync.RWMutex
	series map[int64]*entry
	ext    map[provider.ExternalID]int64 // external ID -> series
	lookup map[string][]posting          // lookup-level key -> titles
	full   map[string][]posting          // full-level key -> titles
	grams  map[string][]gramRef          // trigram -> titles containing it
	ov     *overrides                    // user pins and ignore patterns, nil when none
}

// entry is one indexed series.
type entry struct {
	Series
	titles []indexedTitle
}

// indexedTitle is one title of a series at every normalisation level.
type indexedTitle struct {
	text  string
	kind  store.TitleKind
	f     forms
	grams []string
	// year marks the generated "Title (Year)" alternative.
	year bool
	// derived marks a generated part of a "Franchise: Subtitle" title: the franchise
	// prefix ("Mushoku Tensei" of "Mushoku Tensei: Isekai Ittara Honki Dasu") or the
	// subtitle (suffix true), which is specific to the entry.
	derived, suffix bool
}

// posting points from an index key to one title of one series.
type posting struct {
	series int64
	title  int // index into entry.titles
}

// gramRef is a trigram posting.
type gramRef struct {
	series int64
	title  int
}

// kindRank orders title kinds: user titles beat main titles, which beat synonyms and
// then folder names (DESIGN §2.3).
func kindRank(k store.TitleKind) int {
	switch k {
	case store.TitleUser:
		return 0
	case store.TitleMain:
		return 1
	case store.TitleSynonym:
		return 2
	default:
		return 3
	}
}

// NewEngine builds an engine over the given catalog.
func NewEngine(opts Options, catalog ...Series) *Engine {
	if opts.Threshold <= 0 {
		opts.Threshold = DefaultThreshold
	}
	e := &Engine{
		opts:   opts,
		series: make(map[int64]*entry, len(catalog)),
		ext:    make(map[provider.ExternalID]int64, len(catalog)*2),
		lookup: make(map[string][]posting, len(catalog)*6),
		full:   make(map[string][]posting, len(catalog)*6),
		grams:  make(map[string][]gramRef, len(catalog)*20),
	}
	e.Upsert(catalog...)
	return e
}

// Threshold is the confidence an identified match needs.
func (e *Engine) Threshold() float64 { return e.opts.Threshold }

// Len is the number of indexed series.
func (e *Engine) Len() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.series)
}

// Upsert adds series to the index, replacing any existing entry with the same ID. Call it
// when a series or its titles change; the rest of the index is left alone.
func (e *Engine) Upsert(catalog ...Series) {
	built := make([]*entry, len(catalog))
	for i := range catalog {
		built[i] = buildEntry(catalog[i])
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, en := range built {
		e.remove(en.ID)
		e.series[en.ID] = en
		for _, id := range en.IDs {
			e.ext[id] = en.ID
		}
		for ti := range en.titles {
			t := &en.titles[ti]
			p := posting{series: en.ID, title: ti}
			e.lookup[t.f.lookup] = append(e.lookup[t.f.lookup], p)
			if t.year || t.derived {
				continue // generated forms add nothing at the full level or for fuzzy matching
			}
			e.full[t.f.full] = append(e.full[t.f.full], p)
			for _, g := range t.grams {
				e.grams[g] = append(e.grams[g], gramRef(p))
			}
		}
	}
}

// Remove drops series from the index.
func (e *Engine) Remove(ids ...int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		e.remove(id)
	}
}

// retain drops every series that is not in keep.
func (e *Engine) retain(keep map[int64]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id := range e.series {
		if !keep[id] {
			e.remove(id)
		}
	}
}

func (e *Engine) remove(id int64) {
	en := e.series[id]
	if en == nil {
		return
	}
	delete(e.series, id)
	for _, x := range en.IDs {
		if e.ext[x] == id {
			delete(e.ext, x)
		}
	}
	for _, t := range en.titles {
		dropPosting(e.lookup, t.f.lookup, id)
		dropPosting(e.full, t.f.full, id)
		for _, g := range t.grams {
			refs := e.grams[g][:0]
			for _, r := range e.grams[g] {
				if r.series != id {
					refs = append(refs, r)
				}
			}
			if len(refs) == 0 {
				delete(e.grams, g)
			} else {
				e.grams[g] = refs
			}
		}
	}
}

func dropPosting(m map[string][]posting, key string, id int64) {
	ps, ok := m[key]
	if !ok {
		return
	}
	out := ps[:0]
	for _, p := range ps {
		if p.series != id {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		delete(m, key)
	} else {
		m[key] = out
	}
}

// buildEntry normalises every title of s and adds the generated alternatives: "Title
// (Year)" and the franchise prefix of "Franchise: Subtitle" titles.
func buildEntry(s Series) *entry {
	en := &entry{Series: s}
	seen := make(map[string]bool, len(s.Titles)*3)
	add := func(text string, kind store.TitleKind, year, derived, suffix bool) {
		f := titleForms.get(text)
		key := f.lookup + "\x00" + f.full
		if f.lookup == "" || seen[key] {
			return
		}
		if derived && (seen[f.lookup] || len([]rune(f.lookup)) < minDerivedLen) {
			return // already a real title, or too short to be safe
		}
		seen[key], seen[f.lookup] = true, true
		t := indexedTitle{text: text, kind: kind, f: f, year: year, derived: derived, suffix: suffix}
		if !year && !derived {
			t.grams = Trigrams(f.trigrams)
		}
		en.titles = append(en.titles, t)
	}
	// Stronger kinds first, so a title listed twice keeps its best kind.
	titles := append([]Title(nil), s.Titles...)
	sort.SliceStable(titles, func(i, k int) bool { return kindRank(titles[i].Kind) < kindRank(titles[k].Kind) })
	for _, t := range titles {
		add(t.Text, t.Kind, false, false, false)
	}
	if s.Year > 0 {
		y := strconv.Itoa(s.Year)
		for _, t := range titles {
			if t.Kind == store.TitleMain || t.Kind == store.TitleSynonym {
				add(t.Text+" ("+y+")", t.Kind, true, false, false)
			}
		}
	}
	for _, t := range titles {
		for _, sp := range subtitleSplits(t.Text) {
			add(sp.prefix, t.Kind, false, true, false)
			add(sp.suffix, t.Kind, false, true, true)
		}
	}
	return en
}

// minDerivedLen is the shortest lookup key a generated franchise prefix may have; shorter
// ones ("86", "C3") match too much.
const minDerivedLen = 4

// subtitleSeparators split "Franchise: Subtitle" style titles.
var subtitleSeparators = []string{": ", " -", " –", " —", " ~", "～"}

// split is a title cut at a subtitle separator.
type split struct{ prefix, suffix string }

// subtitleSplits cuts a title at each subtitle separator: "Kaiju No. 8 - Kaijuu 8-gou"
// gives the prefix "Kaiju No. 8" and the suffix "Kaijuu 8-gou".
func subtitleSplits(s string) []split {
	var out []split
	for _, sep := range subtitleSeparators {
		for off := 0; ; {
			i := strings.Index(s[off:], sep)
			if i < 0 {
				break
			}
			i += off
			p, x := strings.TrimSpace(s[:i]), strings.Trim(s[i+len(sep):], " -–—~～")
			if p != "" && x != "" {
				out = append(out, split{p, x})
			}
			off = i + len(sep)
		}
	}
	return out
}
