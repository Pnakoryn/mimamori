// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// The rule pass and stripTrailing skip their regular expressions when a cheap check shows
// they cannot match. These references run every expression unconditionally, the way the
// code did before the checks, and the tests below require identical output.

func applyRulesReference(title string) string {
	s := foldUnicodeReference(title)
	s = strings.ReplaceAll(s, "&", " and ")
	s = reTheAnimation.ReplaceAllString(s, " ")
	s = reThe.ReplaceAllString(s, " ")
	s = reEpisode.ReplaceAllString(s, " ")
	s = reTV.ReplaceAllString(s, " ")
	s = reOADOAV.ReplaceAllString(s, "ova")
	s = reSpecial.ReplaceAllString(s, "sp")
	s = reOrdinalWord.ReplaceAllStringFunc(s, func(w string) string { return ordinals[w] })
	s = reOrdSeason.ReplaceAllString(s, "$1")
	s = reSeasonN.ReplaceAllString(s, "$1")
	s = reSN.ReplaceAllString(s, "$1")
	return reRoman.ReplaceAllStringFunc(s, func(w string) string { return romans[w] })
}

func foldUnicodeReference(s string) string {
	s = norm.NFKC.String(s)
	s = cases.Fold().String(s)
	s = translit.Replace(s)
	d := norm.NFD.String(s)
	d = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) && r != 0x3099 && r != 0x309A {
			return -1
		}
		return r
	}, d)
	return norm.NFC.String(d)
}

func stripTrailingReference(s string) string {
	t := strings.TrimSpace(s)
	for {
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

// equivSamples are titles chosen to hit every rule and its boundaries.
var equivSamples = []string{
	"", " ", "The", "the animation", "Theatre", "Athena", "breathe",
	"Episode 5", "episodes", "(TV)", "Show (tv) 2", "OAD", "OAV", "oavs", "road",
	"Special", "Specials", "specialist", "First Season", "firstly", "Second Series",
	"2nd Season", "3rd series", "Season 2", "season2", "Series 10", "S2", "s02", "S2E01",
	"news2", "II", "III", "Part iv", "Vivid", "xi", "XIII", "civ", "ix-x", "v_v",
	"Kaguya-sama: Love is War - Ultra Romantic (2022) [1080p]", "Shingeki no Kyojin 【完結編】",
	"Ōkami", "ÜBER", "Café", "ｆｕｌｌｗｉｄｔｈ", "K-ON!!", "Re:Zero", "Fate/stay night: UBW",
	"title!!!", "title (", "title )", "(only brackets)", "[x]", "end.", "end…", "a & b",
	"Bocchi the Rock!", "Steins;Gate 0", "Dr. Stone: New World Part 2", "Gintama°",
	"あ゙", "か が", "ｶﾞ", "x ", "tab\t", "line\n",
}

func TestApplyRulesMatchesReference(t *testing.T) {
	for _, s := range equivInputs(t) {
		if got, want := applyRules(s), applyRulesReference(s); got != want {
			t.Errorf("applyRules(%q) = %q, reference %q", s, got, want)
		}
		r := applyRulesReference(s)
		if got, want := stripTrailing(r), stripTrailingReference(r); got != want {
			t.Errorf("stripTrailing(%q) = %q, reference %q", r, got, want)
		}
	}
}

func FuzzApplyRulesMatchesReference(f *testing.F) {
	for _, s := range equivSamples {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := applyRules(s), applyRulesReference(s); got != want {
			t.Fatalf("applyRules(%q) = %q, reference %q", s, got, want)
		}
		if got, want := stripTrailing(s), stripTrailingReference(s); got != want {
			t.Fatalf("stripTrailing(%q) = %q, reference %q", s, got, want)
		}
	})
}

// equivInputs returns the samples plus every catalog title and corpus release name.
func equivInputs(t *testing.T) []string {
	t.Helper()
	in := append([]string(nil), equivSamples...)
	all, _ := loadFixtureCatalog(t)
	for _, s := range all {
		for _, ti := range s.Titles {
			in = append(in, ti.Text)
		}
	}
	for _, c := range loadIDCorpus(t) {
		in = append(in, c.Name)
	}
	return in
}
