// SPDX-License-Identifier: GPL-3.0-or-later

package release

import "strings"

// bclass is what a bracketed group holds.
type bclass uint8

const (
	bText       bclass = iota // free text: an alternative title or a note
	bEmpty                    // "[]"
	bChecksum                 // "[7D35515E]"
	bYear                     // "(2024)"
	bYearRange                // "(2013-2018)"
	bVersion                  // "[v2]"
	bResolution               // "[1080]"
	bType                     // "(OVA)", "(Movie)", "[Movie Pack]", "(OVA 2)"
	bEpisodes                 // "(01-12)", "[156-176TV]"
	bMeta                     // season/part/episode markers: "(Season 2)", "(S1 Complete)", "(EP: 12-23)"
	bTech                     // release tags: "(1080p)", "[HEVC x265 10bit]", "(Batch)"
	bLang                     // language codes: "[ENG]", "(JPN)"
)

func classifyBracket(s string) bclass {
	switch {
	case s == "":
		return bEmpty
	case isChecksum(s):
		return bChecksum
	case yearOf(s) > 0:
		return bYear
	case isYearRange(s):
		return bYearRange
	case isBracketResolution(s) > 0:
		return bResolution
	}
	if v, rest := scanVersion(s); v > 0 && rest == "" {
		return bVersion
	}
	words := strings.Fields(s)
	if _, ok := typeKeyword(words[0]); ok && len(words) <= 2 && !strings.ContainsAny(s, ",+") {
		return bType
	}
	if e, _, ok := parseEpisodes(s, true); ok && episodeTail(s) && (e.Last > e.First || leadingDigits(s) == len(s)) {
		return bEpisodes // "(01-12)", "[156-176TV]", and a lone "[29]" in all-bracket names
	}
	toks := tokenize(s)
	if toks[0].kind == tWord && isMarker(toks, 0) {
		return bMeta
	}
	if isTechItem(strings.SplitN(s, ",", 2)[0]) {
		return bTech
	}
	lang := true
	for _, w := range words {
		if keyword(w) != kwLang {
			lang = false
			break
		}
	}
	if lang {
		return bLang
	}
	return bText
}

// episodeTail accepts what may follow a bracketed range: nothing, or Chinese-style
// "TV" tags ("156-176TV", "01-12TV全集+SP").
func episodeTail(s string) bool {
	i := strings.IndexFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && !strings.ContainsRune("-~–—～vV", r)
	})
	return i < 0 || strings.HasPrefix(s[i:], "TV")
}

func isChecksum(s string) bool {
	if len(s) != 8 {
		return false
	}
	for i := 0; i < 8; i++ {
		c := s[i] | 0x20
		if !isDigit(s[i]) && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isTechItem reports whether a phrase is release tags: at least half of its words are
// technical keywords ("CR WEB-DL 1080p x264", "Dual Audio", "Fixed Audio"). Language
// codes count for neither side ("R2JP DVD-Remux ENG").
func isTechItem(s string) bool {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '+' || r == '/' })
	if len(words) == 0 {
		return false
	}
	n, total := 0, 0
	for _, w := range words {
		switch keyword(w) {
		case kwNone:
			total++
		case kwLang:
		default:
			n++
			total++
		}
	}
	return n > 0 && 2*n >= total
}
