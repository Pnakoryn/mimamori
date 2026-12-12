// SPDX-License-Identifier: GPL-3.0-or-later

// Package relations implements the erengy/anime-relations rule file: it
// parses the rules, redirects continuous or absolute episode numbers to the
// right AniList entry, and keeps a daily-refreshed copy of the file in the
// store's kv_cache with an embedded snapshot as offline fallback.
//
// Redirection uses the AniList column of each rule; rules whose AniList ID is unknown ("?")
// on either side are skipped. The MyAnimeList and Kitsu columns name the same entries, so
// every side of a rule is also a cross reference between the three sites (Refs), one of
// the sources of the cross-provider ID mapping (internal/idmap).
package relations

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Meta is the content of the ::meta section.
type Meta struct {
	Version      string
	LastModified string
}

// Range is an inclusive episode range. Open means the range has no upper
// bound ("13-?").
type Range struct {
	Start, End int
	Open       bool
}

// Contains reports whether ep lies inside the range.
func (r Range) Contains(ep int) bool {
	return ep >= r.Start && (r.Open || ep <= r.End)
}

// Rule redirects episodes Src of AniList entry SrcID to episodes Dst of DstID.
type Rule struct {
	SrcID, DstID int
	Src, Dst     Range
	// SrcTitle is the source's title from the "# Source -> Destination" comment above
	// the rule, "" when there is none.
	SrcTitle string
}

// Ref is one entry as a rule side names it: its MyAnimeList, Kitsu and AniList IDs, 0 when
// unknown ("?").
type Ref struct {
	MAL, Kitsu, AniList int
}

// known is the number of IDs the ref has.
func (r Ref) known() int {
	n := 0
	for _, v := range []int{r.MAL, r.Kitsu, r.AniList} {
		if v > 0 {
			n++
		}
	}
	return n
}

// Table is a parsed rule set. It is immutable and safe for concurrent use.
type Table struct {
	Meta  Meta
	refs  []Ref
	rules []Rule
	index map[int][]int // source AniList ID -> indices into rules, in file order
	into  map[int][]int // destination AniList ID -> indices of rules from other entries
}

// Rules returns a copy of the AniList rules, in file order. The implicit
// self-redirect rules created by "!" directly follow the rule that made them.
func (t *Table) Rules() []Rule { return append([]Rule(nil), t.rules...) }

// Refs returns the entries the rules name with at least two IDs, each once, in file order:
// cross references between MyAnimeList, Kitsu and AniList.
func (t *Table) Refs() []Ref {
	if t == nil {
		return nil
	}
	return append([]Ref(nil), t.refs...)
}

// Len is the number of AniList rules.
func (t *Table) Len() int { return len(t.rules) }

// Redirect maps episode ep of AniList entry anilistID to the entry and
// episode it belongs to. The first matching rule in file order wins. ok is
// false when no rule applies, in which case the input is returned unchanged.
// A self-redirect rule ("!") reports ok with the same entry and episode.
func (t *Table) Redirect(anilistID, episode int) (destID, destEpisode int, ok bool) {
	if t == nil {
		return anilistID, episode, false
	}
	for _, i := range t.index[anilistID] {
		r := t.rules[i]
		if !r.Src.Contains(episode) {
			continue
		}
		dst := r.Dst.Start + (episode - r.Src.Start)
		if !r.Dst.Open && dst > r.Dst.End {
			dst = r.Dst.End
		}
		return r.DstID, dst, true
	}
	return anilistID, episode, false
}

// Hop is a redirection into an entry, found by Into.
type Hop struct {
	// SrcID is the entry whose numbering the episode is in; it may be untracked.
	SrcID int
	// SrcTitle is the source's title from the rule's comment, "" when unknown.
	SrcTitle string
	// Episode is the episode in the destination's own numbering.
	Episode int
}

// Into is Redirect in reverse, for a name already known to belong to destID whose
// episode is in another entry's numbering ("Re:Zero - 80" in the folder of the 4th
// season, with the first season untracked): every source entry that redirects episode
// to destID, with the episode it lands on. For each source the rule Redirect would pick
// decides, so a source whose first matching rule leads elsewhere is left out. Rules that
// renumber an entry onto itself are left out too: Redirect already applies them.
func (t *Table) Into(destID, episode int) []Hop {
	if t == nil {
		return nil
	}
	var out []Hop
	seen := map[int]bool{}
	for _, i := range t.into[destID] {
		r := t.rules[i]
		if seen[r.SrcID] || !r.Src.Contains(episode) {
			continue
		}
		seen[r.SrcID] = true
		d, ep, ok := t.Redirect(r.SrcID, episode)
		if ok && d == destID {
			out = append(out, Hop{SrcID: r.SrcID, SrcTitle: t.rules[t.first(r.SrcID, episode)].SrcTitle, Episode: ep})
		}
	}
	return out
}

// first is the index of the rule Redirect applies to episode of id; call it only when
// one applies.
func (t *Table) first(id, episode int) int {
	for _, i := range t.index[id] {
		if t.rules[i].Src.Contains(episode) {
			return i
		}
	}
	return -1
}

// Parse reads an anime-relations file. Malformed lines are collected and
// returned together (via errors.Join) with the table built from the valid
// ones, so callers can choose to reject partial results.
func Parse(r io.Reader) (*Table, error) {
	t := &Table{index: map[int][]int{}, into: map[int][]int{}}
	seenRef := map[Ref]bool{}
	var errs []error
	section, comment := "", ""
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), string(rune(0xFEFF))))
		switch {
		case line == "":
			comment = ""
			continue
		case strings.HasPrefix(line, "#"):
			comment = strings.TrimSpace(line[1:])
			continue
		case strings.HasPrefix(line, "::"):
			section = line
			continue
		case !strings.HasPrefix(line, "- "):
			errs = append(errs, fmt.Errorf("relations: line %d: unexpected %q", n, line))
			continue
		}
		body := strings.TrimSpace(line[2:])
		switch section {
		case "::meta":
			k, v, found := strings.Cut(body, ":")
			if !found {
				errs = append(errs, fmt.Errorf("relations: line %d: bad meta %q", n, body))
				continue
			}
			switch strings.TrimSpace(k) {
			case "version":
				t.Meta.Version = strings.TrimSpace(v)
			case "last_modified":
				t.Meta.LastModified = strings.TrimSpace(v)
			}
		case "::rules":
			rules, refs, err := parseRule(body)
			if err != nil {
				errs = append(errs, fmt.Errorf("relations: line %d: %w", n, err))
				continue
			}
			for _, ref := range refs {
				if ref.known() >= 2 && !seenRef[ref] {
					seenRef[ref] = true
					t.refs = append(t.refs, ref)
				}
			}
			src, dst := commentTitles(comment)
			for k, rule := range rules {
				rule.SrcTitle = src
				if k > 0 {
					rule.SrcTitle = dst // the "!" self-redirect starts at the destination
				}
				t.index[rule.SrcID] = append(t.index[rule.SrcID], len(t.rules))
				if rule.SrcID != rule.DstID {
					t.into[rule.DstID] = append(t.into[rule.DstID], len(t.rules))
				}
				t.rules = append(t.rules, rule)
			}
		default:
			errs = append(errs, fmt.Errorf("relations: line %d: entry outside a known section", n))
		}
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, fmt.Errorf("relations: read: %w", err))
	}
	return t, errors.Join(errs...)
}

// commentTitles reads the titles of a "# Source -> Destination" rule comment. A
// destination starting with "~" repeats the source title ("~ 2nd Season"). Both are ""
// when the comment has another shape.
func commentTitles(c string) (src, dst string) {
	s, d, found := strings.Cut(c, " -> ")
	s, d = strings.TrimSpace(s), strings.TrimSpace(d)
	if !found || s == "" || d == "" {
		return "", ""
	}
	if rest, ok := strings.CutPrefix(d, "~"); ok {
		d = strings.TrimSpace(s + rest)
	}
	return s, d
}

// parseRule parses "ids:range -> ids:range[!]". It returns no rules for rules without a
// usable AniList ID, and two rules when "!" is present; refs are both sides' IDs.
func parseRule(s string) ([]Rule, []Ref, error) {
	left, right, found := strings.Cut(s, "->")
	if !found {
		return nil, nil, fmt.Errorf("missing %q in %q", "->", s)
	}
	right = strings.TrimSpace(right)
	selfRedirect := strings.HasSuffix(right, "!")
	right = strings.TrimSuffix(right, "!")

	src, srcRange, err := parseSide(left, Ref{}, Range{})
	if err != nil {
		return nil, nil, fmt.Errorf("source: %w", err)
	}
	dst, dstRange, err := parseSide(right, src, srcRange)
	if err != nil {
		return nil, nil, fmt.Errorf("destination: %w", err)
	}
	refs := []Ref{src, dst}
	if src.AniList == 0 || dst.AniList == 0 {
		return nil, refs, nil // AniList ID unknown
	}
	rules := []Rule{{SrcID: src.AniList, DstID: dst.AniList, Src: srcRange, Dst: dstRange}}
	if selfRedirect {
		rules = append(rules, Rule{SrcID: dst.AniList, DstID: dst.AniList, Src: dstRange, Dst: dstRange})
	}
	return rules, refs, nil
}

// parseSide parses "mal|kitsu|anilist:range" (0 for an unknown ID). For the destination,
// "~" repeats the source's value.
func parseSide(s string, src Ref, srcRange Range) (Ref, Range, error) {
	ids, rng, found := strings.Cut(strings.TrimSpace(s), ":")
	if !found {
		return Ref{}, Range{}, fmt.Errorf("missing ':' in %q", s)
	}
	cols := strings.Split(ids, "|")
	if len(cols) != 3 {
		return Ref{}, Range{}, fmt.Errorf("want 3 ID columns, got %d in %q", len(cols), ids)
	}
	var ref Ref
	for i, p := range []struct {
		name string
		dst  *int
		src  int
	}{{"MyAnimeList", &ref.MAL, src.MAL}, {"Kitsu", &ref.Kitsu, src.Kitsu}, {"AniList", &ref.AniList, src.AniList}} {
		switch col := strings.TrimSpace(cols[i]); col {
		case "?":
		case "~":
			*p.dst = p.src
		default:
			v, err := strconv.Atoi(col)
			if err != nil || v <= 0 {
				return Ref{}, Range{}, fmt.Errorf("bad %s ID %q", p.name, col)
			}
			*p.dst = v
		}
	}
	rng = strings.TrimSpace(rng)
	if rng == "~" {
		return ref, srcRange, nil
	}
	r, err := parseRange(rng)
	return ref, r, err
}

func parseRange(s string) (Range, error) {
	lo, hi, isRange := strings.Cut(s, "-")
	start, err := strconv.Atoi(lo)
	if err != nil || start < 0 {
		return Range{}, fmt.Errorf("bad episode %q", s)
	}
	switch {
	case !isRange:
		return Range{Start: start, End: start}, nil
	case hi == "?":
		return Range{Start: start, Open: true}, nil
	}
	end, err := strconv.Atoi(hi)
	if err != nil || end < start {
		return Range{}, fmt.Errorf("bad episode range %q", s)
	}
	return Range{Start: start, End: end}, nil
}
