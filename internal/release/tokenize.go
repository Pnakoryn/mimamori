// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind uint8

const (
	tWord    tokKind = iota // free-text word, punctuation attached ("Re:Zero", "Maou-sama!!")
	tSep                    // stand-alone separator: - – — ~ | / +
	tBracket                // a bracketed group; text is the inner content
)

type token struct {
	kind tokKind
	text string
	open rune // opening bracket rune, for tBracket
}

func (t token) isSep(s string) bool { return t.kind == tSep && t.text == s }

func (t token) isDash() bool {
	return t.kind == tSep && (t.text == "-" || t.text == "–" || t.text == "—")
}

func (t token) isTilde() bool { return t.kind == tSep && (t.text == "~" || t.text == "～") }

// closer maps opening brackets to their closing rune.
func closer(r rune) rune {
	switch r {
	case '[':
		return ']'
	case '(':
		return ')'
	case '{':
		return '}'
	case '【':
		return '】'
	case '（':
		return '）'
	}
	return 0
}

func isCloser(r rune) bool {
	return r == ']' || r == ')' || r == '}' || r == '】' || r == '）'
}

// tokenize splits s into top-level brackets and free-text words. Brackets nest; an
// unclosed bracket runs to the end of the string. Inner text is kept verbatim and
// tokenized again only where a rule needs it.
func tokenize(s string) []token {
	toks := make([]token, 0, 24)
	start := 0 // start of the pending free-text run
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		c := closer(r)
		if c == 0 {
			i += n
			continue
		}
		toks = appendWords(toks, s[start:i])
		end, next := matchBracket(s, i+n, c)
		toks = append(toks, token{kind: tBracket, text: strings.TrimSpace(s[i+n : end]), open: r})
		i, start = next, next
	}
	return appendWords(toks, s[start:])
}

// matchBracket finds the closing rune for a bracket whose content starts at i. It returns
// the end of the content and the index after the closer.
func matchBracket(s string, i int, want rune) (end, next int) {
	stack := []rune{want}
	for j := i; j < len(s); {
		r, n := utf8.DecodeRuneInString(s[j:])
		if c := closer(r); c != 0 {
			stack = append(stack, c)
		} else if isCloser(r) {
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k] == r {
					stack = stack[:k]
					break
				}
			}
			if len(stack) == 0 {
				return j, j + n
			}
		}
		j += n
	}
	return len(s), len(s)
}

func isSepWord(w string) bool {
	switch w {
	case "-", "–", "—", "~", "～", "|", "/", "+":
		return true
	}
	return false
}

// appendWords splits a free-text run into words and stand-alone separators. A "+" glued
// between two words ("S03+OVA") is split off as a separator too.
func appendWords(toks []token, s string) []token {
	for _, w := range strings.Fields(s) {
		if isSepWord(w) {
			toks = append(toks, token{kind: tSep, text: w})
			continue
		}
		// "S02E01-Title", "S02E01-E02-Title": an SxxEyy marker (or range) with the
		// episode title glued on. Split at the last hyphen whose prefix parses.
		if _, _, _, whole := parseSE(w); !whole {
			for k := strings.LastIndexByte(w, '-'); k > 0; k = strings.LastIndexByte(w[:k], '-') {
				if k == len(w)-1 {
					continue
				}
				if _, _, _, ok := parseSE(w[:k]); ok {
					toks = append(toks, token{kind: tWord, text: w[:k]}, token{kind: tSep, text: "-"})
					w = w[k+1:]
					break
				}
			}
		}
		for w != "" {
			k := strings.IndexByte(w, '+')
			if k <= 0 || k == len(w)-1 {
				toks = append(toks, token{kind: tWord, text: w})
				break
			}
			toks = append(toks, token{kind: tWord, text: w[:k]}, token{kind: tSep, text: "+"})
			w = w[k+1:]
		}
	}
	return toks
}

// normalizeSeparators turns "." and "_" into spaces in words that use them as word
// separators ("Bocchi.the.Rock.S01", "[tribute]_mcdull_movie"), leaving single dots
// ("Aldnoah.Zero", "Dr."), decimals ("2.0", "12.5") and codecs ("H.264") alone.
func normalizeSeparators(s string) string {
	fields := strings.Fields(s)
	changed := false
	for i, f := range fields {
		if strings.Count(f, "_") >= 2 {
			f = strings.ReplaceAll(f, "_", " ")
			changed = true
		}
		if separatingDots(f) >= 2 {
			var b strings.Builder
			for j := 0; j < len(f); j++ {
				if f[j] == '.' && isSeparatingDot(f, j) {
					b.WriteByte(' ')
				} else {
					b.WriteByte(f[j])
				}
			}
			f = b.String()
			changed = true
		}
		fields[i] = f
	}
	if !changed {
		return s
	}
	return strings.Join(fields, " ")
}

func separatingDots(f string) int {
	n := 0
	for j := 0; j < len(f); j++ {
		if f[j] == '.' && isSeparatingDot(f, j) {
			n++
		}
	}
	return n
}

// isSeparatingDot reports whether the dot at f[j] separates words rather than being part
// of a decimal ("2.0", "12.5") or a codec name ("H.264", "x.265").
func isSeparatingDot(f string, j int) bool {
	if j == 0 || j == len(f)-1 {
		return true
	}
	if isDigit(f[j-1]) && isDigit(f[j+1]) && (j+2 == len(f) || !isAlnum(f[j+2])) {
		return false
	}
	codec := j+3 < len(f) && f[j+1] == '2' && f[j+2] == '6' && (f[j+3] == '4' || f[j+3] == '5')
	if codec && (f[j-1]|0x20 == 'h' || f[j-1]|0x20 == 'x') && (j == 1 || !isAlnum(f[j-2])) {
		return false
	}
	return true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isAlnum(c byte) bool {
	return isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

// cleanSpace replaces every Unicode space with an ASCII space and trims the result.
func cleanSpace(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r != ' ' && unicode.IsSpace(r) }) {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s))
}

// core strips punctuation that hangs off a word ("S3," "4:" "~Second" "Season~" "-EPISODE")
// so it can be compared against keyword tables.
func core(w string) string {
	return strings.TrimFunc(w, func(r rune) bool {
		switch r {
		case ',', ';', ':', '!', '?', '.', '~', '～', '-', '"', '\'', '`', '*', '(', ')', '[', ']':
			return true
		}
		return false
	})
}

// hasCJK reports whether s contains Han, Hiragana, Katakana or Hangul characters.
func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			return true
		}
	}
	return false
}

// hasLatin reports whether s contains an ASCII letter.
func hasLatin(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i] | 0x20; c >= 'a' && c <= 'z' {
			return true
		}
	}
	return false
}
