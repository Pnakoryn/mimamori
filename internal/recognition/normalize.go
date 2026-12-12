// SPDX-License-Identifier: GPL-3.0-or-later

// Package recognition identifies anime from release titles. This file holds the
// normalisation base layer: it reduces a title to a canonical form so that spelling
// variants ("Season 2", "2nd Season", "II", "S2") compare equal. The rules are derived
// from the description in docs/DESIGN.md §2.3, not from Taiga's source.
package recognition

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Level selects how aggressively Normalize reduces a title. Each level builds on the
// previous one.
type Level uint8

// Normalisation levels.
const (
	// LevelMinimal applies Unicode, transliteration and word rules and collapses
	// whitespace, but keeps punctuation. Meant for display-adjacent comparison.
	LevelMinimal Level = iota
	// LevelTrigrams also turns punctuation into spaces (apostrophes are dropped), so
	// that word boundaries survive. Meant as input to Trigrams.
	LevelTrigrams
	// LevelLookup removes all punctuation and whitespace. Used for exact index lookups.
	LevelLookup
	// LevelFull is LevelLookup after also stripping trailing brackets and punctuation
	// such as "(2019)", "[Uncensored]" or "!".
	LevelFull
)

func (l Level) String() string {
	switch l {
	case LevelMinimal:
		return "minimal"
	case LevelTrigrams:
		return "trigrams"
	case LevelLookup:
		return "lookup"
	case LevelFull:
		return "full"
	}
	return "unknown"
}

var (
	reTheAnimation = regexp.MustCompile(`\bthe animation\b`)
	reThe          = regexp.MustCompile(`\bthe\b`)
	reEpisode      = regexp.MustCompile(`\bepisode\b`)
	reTV           = regexp.MustCompile(`\(tv\)`)
	reOADOAV       = regexp.MustCompile(`\bo(?:ad|av)\b`)
	reSpecial      = regexp.MustCompile(`\bspecials?\b`)
	reOrdinalWord  = regexp.MustCompile(`\b(?:first|second|third|fourth|fifth|sixth|seventh|eighth|ninth)\b`)
	reOrdSeason    = regexp.MustCompile(`\b(\d+)(?:st|nd|rd|th)\s+(?:season|series)\b`)
	reSeasonN      = regexp.MustCompile(`\b(?:season|series)\s*(\d+)\b`)
	reSN           = regexp.MustCompile(`\bs(\d+)\b`)
	reRoman        = regexp.MustCompile(`\b(?:ii|iii|iv|v|vi|vii|viii|ix|xi|xii|xiii)\b`)
	reTrailing     = regexp.MustCompile(`\s*(?:[(\[{【「『〈《][^)\]}】」』〉》]*[)\]}】」』〉》])\s*$`)
	reTrailingP    = regexp.MustCompile(`[\s\p{P}\p{S}]+$`)
)

var (
	ordinals = map[string]string{
		"first": "1st", "second": "2nd", "third": "3rd", "fourth": "4th", "fifth": "5th",
		"sixth": "6th", "seventh": "7th", "eighth": "8th", "ninth": "9th",
	}
	romans = map[string]string{
		"ii": "2", "iii": "3", "iv": "4", "v": "5", "vi": "6", "vii": "7",
		"viii": "8", "ix": "9", "xi": "11", "xii": "12", "xiii": "13",
	}
	translit = strings.NewReplacer(
		"ō", "ou", "Ō", "ou", "ū", "uu", "Ū", "uu",
		"@", "a", "×", "x", "꞉", ":",
	)
	apostrophes = strings.NewReplacer("'", "", "’", "", "‘", "", "ʼ", "", "`", "")
)

// Normalize reduces title to its canonical form at the given level.
func Normalize(title string, level Level) string {
	s := applyRules(title)
	if level == LevelFull {
		s = stripTrailing(s)
	}
	switch level {
	case LevelMinimal:
		return strings.Join(strings.Fields(s), " ")
	case LevelTrigrams:
		return trigramForm(s)
	default:
		// Lookup and full: the lookup form below.
	}
	return lookupForm(s)
}

// forms holds a title at every level. normalizeForms computes them sharing the costly
// rule pass, which matters when the title index is built or a release is identified.
type forms struct {
	minimal, trigrams, lookup, full string
}

func normalizeForms(title string) forms {
	s := applyRules(title)
	f := forms{
		minimal:  strings.Join(strings.Fields(s), " "),
		trigrams: trigramForm(s),
		lookup:   lookupForm(s),
	}
	if t := stripTrailing(s); t != s {
		f.full = lookupForm(t)
	} else {
		f.full = f.lookup
	}
	return f
}

// applyRules runs the Unicode, transliteration and word rules shared by every level.
// Each rule is guarded by a cheap check for a literal its pattern cannot match without,
// so the backtracking matcher only runs on titles that might contain the word; the
// result is the same as running every rule unconditionally.
func applyRules(title string) string {
	s := foldUnicode(title)
	s = strings.ReplaceAll(s, "&", " and ")
	if strings.Contains(s, "the") {
		s = reTheAnimation.ReplaceAllString(s, " ")
		s = reThe.ReplaceAllString(s, " ")
	}
	if strings.Contains(s, "episode") {
		s = reEpisode.ReplaceAllString(s, " ")
	}
	if strings.Contains(s, "(tv)") {
		s = reTV.ReplaceAllString(s, " ")
	}
	if strings.Contains(s, "oad") || strings.Contains(s, "oav") {
		s = reOADOAV.ReplaceAllString(s, "ova")
	}
	if strings.Contains(s, "special") {
		s = reSpecial.ReplaceAllString(s, "sp")
	}
	if hasOrdinalWord(s) {
		s = reOrdinalWord.ReplaceAllStringFunc(s, func(w string) string { return ordinals[w] })
	}
	if strings.Contains(s, "season") || strings.Contains(s, "series") {
		s = reOrdSeason.ReplaceAllString(s, "$1")
		s = reSeasonN.ReplaceAllString(s, "$1")
	}
	if hasSDigit(s) {
		s = reSN.ReplaceAllString(s, "$1")
	}
	if hasRomanWord(s) {
		s = reRoman.ReplaceAllStringFunc(s, func(w string) string { return romans[w] })
	}
	return s
}

func hasOrdinalWord(s string) bool {
	for w := range ordinals {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// hasSDigit reports whether s contains an "s" directly followed by a digit, which reSN
// needs.
func hasSDigit(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == 's' && s[i+1] >= '0' && s[i+1] <= '9' {
			return true
		}
	}
	return false
}

// hasRomanWord reports whether a maximal run of ASCII word characters in s is one of
// the numerals in romans, which is exactly where reRoman's \b...\b can match.
func hasRomanWord(s string) bool {
	start := -1
	for i := 0; i <= len(s); i++ {
		if i < len(s) && isASCIIWord(s[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			if _, ok := romans[s[start:i]]; ok {
				return true
			}
			start = -1
		}
	}
	return false
}

// isASCIIWord matches RE2's \w, the class \b is defined on.
func isASCIIWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func trigramForm(s string) string {
	return strings.Join(strings.FieldsFunc(apostrophes.Replace(s), isSeparator), " ")
}

func lookupForm(s string) string {
	return strings.Map(func(r rune) rune {
		if isSeparator(r) {
			return -1
		}
		return r
	}, apostrophes.Replace(s))
}

// foldUnicode applies NFKC, casefolding, transliteration and mark stripping.
func foldUnicode(s string) string {
	if isASCII(s) {
		// NFKC, NFD and NFC leave ASCII unchanged, it has no marks, and its case folding
		// is lowercasing.
		return translit.Replace(strings.ToLower(s))
	}
	s = norm.NFKC.String(strings.ToValidUTF8(s, "\uFFFD"))
	s = cases.Fold().String(s)
	s = translit.Replace(s)
	d := norm.NFD.String(s)
	d = strings.Map(func(r rune) rune {
		// U+3099/U+309A are kana (han)dakuten: dropping them would merge か and が.
		if unicode.Is(unicode.Mn, r) && r != 0x3099 && r != 0x309A {
			return -1
		}
		return r
	}, d)
	return norm.NFC.String(d)
}

// isSeparator reports whether r is punctuation, a symbol or whitespace.
func isSeparator(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
}

// stripTrailing removes trailing bracket groups and punctuation. If that would leave
// nothing, s is returned unchanged.
func stripTrailing(s string) string {
	t := strings.TrimSpace(s)
	// Both patterns end in a space, punctuation or symbol (closing brackets are
	// punctuation), so a title ending in anything else is done.
	for endsInSeparator(t) {
		u := reTrailing.ReplaceAllString(t, "")
		if u == t {
			u = reTrailingP.ReplaceAllString(t, "")
		}
		if u == t {
			break
		}
		t = u
	}
	if strings.TrimFunc(t, isSeparator) == "" {
		return s
	}
	return t
}

// Trigrams returns the distinct rune trigrams of s in order of first appearance. A
// non-empty string shorter than three runes yields itself as its only gram. Pass a
// string normalised with LevelTrigrams.
func Trigrams(s string) []string {
	r := []rune(s)
	if len(r) == 0 {
		return nil
	}
	if len(r) < 3 {
		return []string{s}
	}
	seen := make(map[string]struct{}, len(r))
	out := make([]string, 0, len(r)-2)
	for i := 0; i+3 <= len(r); i++ {
		g := string(r[i : i+3])
		if _, ok := seen[g]; ok {
			continue
		}
		seen[g] = struct{}{}
		out = append(out, g)
	}
	return out
}

// TrigramSimilarity is the Dice coefficient of the trigram sets of a and b, in [0, 1].
// Two empty strings are not similar (0).
func TrigramSimilarity(a, b string) float64 {
	ta, tb := Trigrams(a), Trigrams(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	set := make(map[string]struct{}, len(ta))
	for _, g := range ta {
		set[g] = struct{}{}
	}
	common := 0
	for _, g := range tb {
		if _, ok := set[g]; ok {
			common++
		}
	}
	return 2 * float64(common) / float64(len(ta)+len(tb))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// titleForms memoises normalizeForms for catalog titles. Every engine rebuild (after a
// list sync or an alias edit) normalises the same titles again, and the rule pass
// dominates the build. Titles come from the catalog, so the set is bounded by it; the
// cache is cleared when it grows past maxTitleForms anyway, in case it is fed other text.
var titleForms = formsCache{m: map[string]forms{}}

const maxTitleForms = 1 << 17

type formsCache struct {
	mu sync.Mutex
	m  map[string]forms
}

func (c *formsCache) get(title string) forms {
	c.mu.Lock()
	f, ok := c.m[title]
	c.mu.Unlock()
	if ok {
		return f
	}
	f = normalizeForms(title)
	c.mu.Lock()
	if len(c.m) >= maxTitleForms {
		clear(c.m)
	}
	c.m[title] = f
	c.mu.Unlock()
	return f
}

// endsInSeparator reports whether the last rune of s is a space, punctuation or a symbol.
func endsInSeparator(s string) bool {
	r, n := utf8.DecodeLastRuneInString(s)
	return n > 0 && (unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r))
}
