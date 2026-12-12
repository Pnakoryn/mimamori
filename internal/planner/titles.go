// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// searchTitles returns the texts to search a series by, best first: the user's extra
// queries (as written), the romaji and English titles, the user's aliases, then the
// shortest synonym. Titles without Latin letters or digits are left out (the searched
// category is English-translated), and so are titles that normalise to one already listed.
func (r *run) searchTitles(ctx context.Context, s *store.Series) ([]string, error) {
	extra, err := r.pl.st.ListSeriesQueries(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	titles, err := r.pl.st.ListTitles(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	add := func(text string, clean bool) {
		text = strings.TrimSpace(text)
		if clean {
			text = searchText(text)
		}
		key := recognition.Normalize(text, recognition.LevelLookup)
		if text == "" || key == "" || seen[key] || (clean && !hasLatin(text)) {
			return
		}
		seen[key] = true
		out = append(out, text)
	}
	for _, q := range extra {
		add(q, false)
	}
	add(s.TitleRomaji, true)
	add(s.TitleEnglish, true)
	var synonym string
	for _, t := range titles {
		switch t.Kind {
		case store.TitleUser:
			add(t.Title, true)
		case store.TitleSynonym:
			c := searchText(t.Title)
			if !hasLatin(c) || utf8.RuneCountInString(c) < 3 {
				continue
			}
			if synonym == "" || utf8.RuneCountInString(c) < utf8.RuneCountInString(synonym) ||
				(utf8.RuneCountInString(c) == utf8.RuneCountInString(synonym) && c < synonym) {
				synonym = c
			}
		default:
			// Main and folder titles are not searched here.
		}
	}
	add(synonym, true)
	return out, nil
}

// searchText makes a title safe as nyaa search terms: quotes, brackets, "|" and "*" are
// operators there, and so is a leading "-" (exclude) or "+".
func searchText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '"', '|', '(', ')', '[', ']', '{', '}', '*':
			return ' '
		}
		return r
	}, s)
	words := strings.Fields(s)
	out := words[:0]
	for _, w := range words {
		if w = strings.TrimLeft(w, "-+"); w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// hasLatin reports whether s has an ASCII letter or digit.
func hasLatin(s string) bool {
	for _, r := range s {
		if r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return true
		}
	}
	return false
}
