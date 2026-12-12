// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"strings"
	"unicode/utf8"
)

func leadingDigits(s string) int {
	n := 0
	for n < len(s) && isDigit(s[n]) {
		n++
	}
	return n
}

// atoi converts a short run of ASCII digits; callers guarantee the input.
func atoi(s string) int {
	n := 0
	for i := 0; i < len(s) && i < 9; i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// scanNum reads an episode-sized number ("7", "012", "1216", "12.5") from the start of s.
func scanNum(s string) (v float64, rest string, ok bool) {
	n := leadingDigits(s)
	if n == 0 || n > 4 {
		return 0, s, false
	}
	v = float64(atoi(s[:n]))
	if n+1 < len(s) && s[n] == '.' && isDigit(s[n+1]) && (n+2 == len(s) || !isDigit(s[n+2])) {
		v += float64(s[n+1]-'0') / 10
		n += 2
	}
	return v, s[n:], true
}

// scanVersion reads a "v2" suffix.
func scanVersion(s string) (ver int, rest string) {
	if len(s) >= 2 && (s[0] == 'v' || s[0] == 'V') {
		if n := leadingDigits(s[1:]); n > 0 && n <= 2 {
			return atoi(s[1 : 1+n]), s[1+n:]
		}
	}
	return 0, s
}

// skipRangeSep skips one range separator: "-", "~", "～", "–" or "—".
func skipRangeSep(s string) (string, bool) {
	if s == "" {
		return s, false
	}
	if s[0] == '-' || s[0] == '~' {
		return s[1:], true
	}
	r, n := utf8.DecodeRuneInString(s)
	if r == '–' || r == '—' || r == '～' {
		return s[n:], true
	}
	return s, false
}

// parseEpisodes parses an episode number or range: "12", "12.5", "12v2", "01-12",
// "01~13", "01–03", "001-293". allowTail accepts trailing text after a range (used for
// "[156-176TV]").
func parseEpisodes(s string, allowTail bool) (e Episodes, ver int, ok bool) {
	a, rest, ok := scanNum(s)
	if !ok {
		return e, 0, false
	}
	ver, rest = scanVersion(rest)
	e = Episodes{a, a}
	if rest == "" {
		return e, ver, true
	}
	r2, isRange := skipRangeSep(rest)
	if !isRange || ver != 0 {
		return e, 0, false
	}
	b, rest, ok := scanNum(r2)
	if !ok || b < a {
		return Episodes{}, 0, false
	}
	ver, rest = scanVersion(rest)
	if rest != "" && !allowTail {
		return Episodes{}, 0, false
	}
	return Episodes{a, b}, ver, true
}

// isYear reports whether n is plausibly a release year.
func isYear(n int) bool { return n >= 1950 && n <= 2035 }

// yearOf returns the year a word or bracket names ("2024", "(2024)").
func yearOf(s string) int {
	if len(s) == 4 && leadingDigits(s) == 4 {
		if y := atoi(s); isYear(y) {
			return y
		}
	}
	return 0
}

// isYearRange reports "2013-2018", "2016+2017".
func isYearRange(s string) bool {
	if len(s) != 9 || (s[4] != '-' && s[4] != '+') {
		return false
	}
	return yearOf(s[:4]) > 0 && yearOf(s[5:]) > 0
}

// parseSeasonToken parses "S2", "S03", "S03v2", "S1-S5" and "S01-S02" (first season).
func parseSeasonToken(w string) (season, ver int, isRange, ok bool) {
	if len(w) < 2 || (w[0] != 'S' && w[0] != 's') {
		return 0, 0, false, false
	}
	n := leadingDigits(w[1:])
	if n == 0 || n > 2 {
		return 0, 0, false, false
	}
	season = atoi(w[1 : 1+n])
	rest := w[1+n:]
	ver, rest = scanVersion(rest)
	if rest == "" {
		return season, ver, false, true
	}
	if rest[0] == '-' && ver == 0 {
		r := rest[1:]
		if r != "" && (r[0] == 'S' || r[0] == 's') {
			r = r[1:]
		}
		if m := leadingDigits(r); m > 0 && m <= 2 && m == len(r) {
			return season, 0, true, true
		}
	}
	return 0, 0, false, false
}

// parseSE parses the SxxEyy family: "S01E05", "S01E05v2", "S01E01-E13", "S01E03-04",
// "S00E01-S00E03" and anything after a trailing "/" ("S00E01-S00E03/13-15").
func parseSE(w string) (season int, e Episodes, ver int, ok bool) {
	if len(w) < 4 || (w[0] != 'S' && w[0] != 's') {
		return 0, e, 0, false
	}
	n := leadingDigits(w[1:])
	if n == 0 || n > 2 || 1+n >= len(w) || (w[1+n] != 'E' && w[1+n] != 'e') {
		return 0, e, 0, false
	}
	season = atoi(w[1 : 1+n])
	rest := w[2+n:]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	a, rest, ok := scanNum(rest)
	if !ok {
		return 0, e, 0, false
	}
	ver, rest = scanVersion(rest)
	e = Episodes{a, a}
	if rest == "" {
		return season, e, ver, true
	}
	if rest[0] != '-' {
		return 0, Episodes{}, 0, false
	}
	rest = rest[1:]
	if len(rest) > 0 && (rest[0] == 'S' || rest[0] == 's') {
		m := leadingDigits(rest[1:])
		if m == 0 || 1+m >= len(rest) {
			return 0, Episodes{}, 0, false
		}
		rest = rest[1+m:]
	}
	if len(rest) > 0 && (rest[0] == 'E' || rest[0] == 'e') {
		rest = rest[1:]
	}
	b, rest, ok := scanNum(rest)
	if !ok || b < a {
		return 0, Episodes{}, 0, false
	}
	if v, r := scanVersion(rest); r == "" {
		if v > 0 {
			ver = v
		}
		return season, Episodes{a, b}, ver, true
	}
	return 0, Episodes{}, 0, false
}

// parsePrefixedEpisode parses "E01", "E01-E05", "EP240", "Ep1-26".
func parsePrefixedEpisode(w string) (e Episodes, ver int, ok bool) {
	var rest string
	switch {
	case len(w) > 2 && (w[0] == 'E' || w[0] == 'e') && (w[1] == 'P' || w[1] == 'p') && isDigit(w[2]):
		rest = w[2:]
	case len(w) > 1 && (w[0] == 'E' || w[0] == 'e') && isDigit(w[1]):
		rest = w[1:]
	default:
		return e, 0, false
	}
	// "E01-E05": drop the second prefix before parsing the range.
	if i := strings.IndexByte(rest, '-'); i > 0 && i+1 < len(rest) && (rest[i+1] == 'E' || rest[i+1] == 'e') {
		rest = rest[:i+1] + rest[i+2:]
	}
	return parseEpisodes(rest, false)
}

var ordinalWords = map[string]int{
	"first": 1, "second": 2, "third": 3, "fourth": 4, "fifth": 5,
	"sixth": 6, "seventh": 7, "eighth": 8, "ninth": 9, "tenth": 10,
}

// parseOrdinal parses "2nd", "3rd", "4th" and "Second".
func parseOrdinal(w string) (int, bool) {
	l := strings.ToLower(w)
	if n := leadingDigits(l); n > 0 && n <= 2 {
		switch l[n:] {
		case "st", "nd", "rd", "th":
			return atoi(l[:n]), true
		}
		return 0, false
	}
	n, ok := ordinalWords[l]
	return n, ok
}

var romans = map[string]int{"I": 1, "II": 2, "III": 3, "IV": 4, "V": 5, "VI": 6, "VII": 7, "VIII": 8, "IX": 9, "X": 10}

// parseRoman parses the small Roman numerals used for seasons and parts ("I" … "X").
func parseRoman(w string) (int, bool) {
	n, ok := romans[strings.ToUpper(w)]
	return n, ok
}

var cjkDigits = []rune("〇一二三四五六七八九")

// parseCJKNumber parses ASCII, full-width and Chinese numerals up to 99 ("05", "５", "三", "十二").
func parseCJKNumber(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	if n := leadingDigits(s); n == len(s) && n <= 4 {
		return atoi(s), true
	}
	digit := func(r rune) int {
		if r >= '０' && r <= '９' {
			return int(r - '０')
		}
		for i, c := range cjkDigits {
			if c == r {
				return i
			}
		}
		return -1
	}
	total, cur, seen := 0, 0, false
	for _, r := range s {
		switch d := digit(r); {
		case r == '十':
			if !seen && cur == 0 {
				cur = 1
			}
			total += cur * 10
			cur, seen = 0, true
		case d >= 0:
			cur = cur*10 + d
			seen = true
		default:
			return 0, false
		}
	}
	return total + cur, seen
}

// parseCJKMarker parses "第3话", "第05話", "第12集" (episode) and "第三季" (season).
func parseCJKMarker(w string) (n int, season, ok bool) {
	rest, found := strings.CutPrefix(w, "第")
	if !found {
		return 0, false, false
	}
	r, size := utf8.DecodeLastRuneInString(rest)
	switch r {
	case '话', '話', '集':
	case '季', '期':
		season = true
	default:
		return 0, false, false
	}
	n, ok = parseCJKNumber(strings.TrimSpace(rest[:len(rest)-size]))
	return n, season, ok
}
