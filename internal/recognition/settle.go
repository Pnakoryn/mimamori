// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/release"
)

// Settling a tie: two entries of a franchise can share a title once punctuation is gone
// ("Kaguya-sama: Love is War" and "Kaguya-sama: Love is War?"), and a library folder
// cannot carry the difference anyway ("?" and ":" are not allowed in Windows or SMB
// names). The folder name then ties. What the folder holds usually tells them apart.

// scoreSettled is the confidence of a tie that the folder's contents settled.
const scoreSettled = 0.88

// FolderContents is what a library folder holds, for Settle.
type FolderContents struct {
	// Name is the folder name; a year in it ("Show (2019)") counts.
	Name string
	// Files are the parsed names of the episode files inside, subfolders that say
	// nothing of their own ("1080p", "[Group] Show (01-12)") included.
	Files []release.Info
	// SeasonFolders is set when the folder has season subfolders ("Season 2"): it is the
	// franchise's first season.
	SeasonFolders bool
}

// Settle chooses one of the tied series of a folder name (Match.Tied) from what the
// folder holds. Each rule keeps the candidates that do best on it, as long as one is
// left; the first rule that leaves exactly one decides:
//  1. year: the folder name's year is the entry's season year (or one off);
//  2. fit: the most files fit the entry as the folder's series (IdentifyIn): their
//     stated season, counted along the SEQUEL relations from the franchise's first entry,
//     their type and their episode numbers against its episode count;
//  3. names: most files (more than half) are identified as the entry by their own name;
//  4. relations: a folder with season subfolders is its franchise's first entry;
//  5. punctuation: most files' own names match the entry's title with its punctuation
//     ("Kokurasetai" for season 1, "Kokurasetai?" for season 2).
//
// The result is Identified only when one candidate is left; otherwise it is unidentified
// with the remaining candidates in Tied, and the folder must be mapped by hand.
func (e *Engine) Settle(tied []int64, fc FolderContents) Match {
	e.mu.RLock()
	var left []int64
	for _, id := range tied {
		if e.series[id] != nil && !slices.Contains(left, id) {
			left = append(left, id)
		}
	}
	e.mu.RUnlock()
	if len(left) == 0 {
		return Match{Method: MethodNone}
	}
	var notes []string
	// keep applies one rule: the candidates with the best score (at least need) stay.
	keep := func(rule string, need int, score func(id int64) int) bool {
		if len(left) < 2 {
			return len(left) == 1
		}
		best := 0
		scores := make([]int, len(left))
		for i, id := range left {
			scores[i] = score(id)
			best = max(best, scores[i])
		}
		if best < max(need, 1) {
			return false
		}
		var out []int64
		for i, id := range left {
			if scores[i] == best {
				out = append(out, id)
			}
		}
		if len(out) < len(left) {
			notes = append(notes, rule)
		}
		left = out
		return len(left) == 1
	}

	year := release.Parse(fc.Name).Year
	own := make([]Match, len(fc.Files))
	for i := range fc.Files {
		own[i] = e.Identify(fc.Files[i])
	}
	// A vote by name needs most of the files: one odd name among many that tie says little.
	majority := len(fc.Files)/2 + 1
	decided := keep("the folder's year is the season year", 1, func(id int64) int {
		y := e.year(id)
		switch {
		case year == 0 || y == 0:
			return 0
		case y == year:
			return 2
		case y == year-1 || y == year+1:
			return 1
		}
		return 0
	}) || keep("more files fit it (season, type and episode numbers)", 1, func(id int64) int {
		n := 0
		for _, info := range fc.Files {
			if info.Episodes == nil && info.Type == release.TypeTV {
				continue
			}
			if m := e.IdentifyIn(info, id, 1); m.Identified && m.SeriesID == id && m.Episodes != nil {
				n++
			}
		}
		return n
	}) || keep("most files are named after it", majority, func(id int64) int {
		n := 0
		for _, m := range own {
			if m.Identified && m.SeriesID == id {
				n++
			}
		}
		return n
	}) || keep("the folder has season folders, so it is the first season", 1, func(id int64) int {
		if fc.SeasonFolders && e.Root(id) == id {
			return 1
		}
		return 0
	}) || keep("most files carry its title's punctuation", majority, func(id int64) int {
		n := 0
		for i := range fc.Files {
			if e.punctuated(fc.Files[i].Title, id, left) {
				n++
			}
		}
		return n
	})

	m := Match{SeriesID: left[0], Method: MethodContents, Notes: notes}
	if decided {
		m.Confidence = scoreSettled
		m.Identified = m.Confidence >= e.opts.Threshold
		m.Notes = append([]string{"the folder name fits " + strconv.Itoa(len(tied)) + " series; its contents decided"}, notes...)
		return m
	}
	m.Confidence, m.Tied = ambiguousCap, left
	m.Notes = append(m.Notes, "the folder name fits "+strconv.Itoa(len(left))+" series and its contents do not tell them apart: "+e.titles(left))
	return m
}

// punctuated reports whether title, or the franchise prefix or subtitle of it, equals a
// title of series id with its punctuation ("Hataraku Maou-sama!!" is season 2's, "Maou-sama!"
// season 1's).
//
// A missing character that file names cannot hold proves nothing: "?" and ":" are not
// allowed on Windows or SMB shares, so "Kaguya-sama wa Kokurasetai" may well be season 2
// ("Kokurasetai?") renamed by the uploader's file system. Such a title does not count for
// id when another of the rivals has a title that differs from it only by those characters.
func (e *Engine) punctuated(title string, id int64, rivals []int64) bool {
	if title == "" {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	en := e.series[id]
	if en == nil {
		return false
	}
	qs := []forms{normalizeForms(title)}
	for _, sp := range subtitleSplits(title) {
		qs = append(qs, normalizeForms(sp.prefix), normalizeForms(sp.suffix))
	}
	for _, q := range qs {
		if !slices.ContainsFunc(en.titles, func(t indexedTitle) bool {
			return t.f.lookup == q.lookup && t.f.minimal == q.minimal
		}) {
			continue
		}
		lost := false // a rival's title differs only by characters a file name cannot hold
		for _, o := range rivals {
			if oe := e.series[o]; o != id && oe != nil {
				lost = lost || slices.ContainsFunc(oe.titles, func(t indexedTitle) bool {
					return t.f.lookup == q.lookup && t.f.minimal != q.minimal && unsafeOnly(t.f.minimal, q.minimal)
				})
			}
		}
		if !lost {
			return true
		}
	}
	return false
}

// unsafeChars cannot appear in Windows (and SMB) file names.
const unsafeChars = `\/:*?"<>|`

// unsafeOnly reports whether a becomes b by dropping characters a file name cannot hold
// (and the spaces next to them).
func unsafeOnly(a, b string) bool {
	strip := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if strings.ContainsRune(unsafeChars, r) {
				return ' '
			}
			return r
		}, s)
		return strings.Join(strings.Fields(s), " ")
	}
	return strip(a) == strip(b) && len(a) > len(b)
}

func (e *Engine) year(id int64) int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if en := e.series[id]; en != nil {
		return en.Year
	}
	return 0
}

// titles lists series for a note: "Title [id], Title [id]".
func (e *Engine) titles(ids []int64) string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		t := ""
		if en := e.series[id]; en != nil {
			t = firstTitle(en) + " "
		}
		parts = append(parts, t+"["+strconv.FormatInt(id, 10)+"]")
	}
	return strings.Join(parts, ", ")
}
