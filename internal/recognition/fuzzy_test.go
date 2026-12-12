// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

func TestJaroWinkler(t *testing.T) {
	tests := []struct {
		a, b string
		want float64
	}{
		{"martha", "marhta", 0.961},
		{"dwayne", "duane", 0.84},
		{"dixon", "dicksonx", 0.813},
		{"abc", "abc", 1},
		{"", "", 1},
		{"abc", "", 0},
		{"abc", "xyz", 0},
	}
	for _, tt := range tests {
		if got := JaroWinkler(tt.a, tt.b); !near(got, tt.want) {
			t.Errorf("JaroWinkler(%q, %q) = %.4f, want %.3f", tt.a, tt.b, got, tt.want)
		}
	}
	// Long inputs take the heap path.
	long := "abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz"
	if got := JaroWinkler(long, long+"x"); got < 0.99 {
		t.Errorf("long strings: %.4f", got)
	}
}

func TestLevenshteinSimilarity(t *testing.T) {
	tests := []struct {
		a, b string
		want float64
	}{
		{"kitten", "sitting", 1 - 3.0/7},
		{"", "", 1},
		{"abc", "", 0},
		{"フリーレン", "フリーレン", 1},
		{"フリーレン", "フリレン", 0.8},
	}
	for _, tt := range tests {
		if got := LevenshteinSimilarity(tt.a, tt.b); !near(got, tt.want) {
			t.Errorf("LevenshteinSimilarity(%q, %q) = %.4f, want %.4f", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestOverlapScore(t *testing.T) {
	if got := OverlapScore("frieren", "frieren"); !near(got, 1) {
		t.Errorf("equal = %v", got)
	}
	if got := OverlapScore("", ""); got != 1 {
		t.Errorf("both empty = %v", got)
	}
	if got := OverlapScore("a", ""); got != 0 {
		t.Errorf("one empty = %v", got)
	}
	// A title contained at the start of a longer one scores better than a title that
	// only shares letters.
	prefix := OverlapScore("kaguyasama", "kaguyasamawakokurasetai")
	other := OverlapScore("kaguyasama", "kakushigoto")
	if prefix <= other {
		t.Errorf("prefix %.3f <= unrelated %.3f", prefix, other)
	}
	// prefix 10/10, substring 10/10, subsequence 10/23.
	if want := (1 + 1 + 10.0/23) / 3; !near(prefix, want) {
		t.Errorf("prefix score = %.4f, want %.4f", prefix, want)
	}
}

func TestSimilarity(t *testing.T) {
	sim := func(a, b string) float64 {
		fa, fb := normalizeForms(a), normalizeForms(b)
		return Similarity(fa.lookup, fb.lookup, fa.trigrams, fb.trigrams)
	}
	if got := sim("Sousou no Frieren", "Sousou no Frieren"); got != 1 {
		t.Errorf("equal = %v", got)
	}
	similar := sim("Sousou no Frieren", "Sousou no Furiiren")
	far := sim("Sousou no Frieren", "Spy x Family")
	if similar < 0.85 || far > 0.6 || similar <= far {
		t.Errorf("similar %.3f, far %.3f", similar, far)
	}
	for _, p := range [][2]string{{"a", "b"}, {"x", "xxxxxxxxxxxxxxxx"}, {"one piece", "onepiece film red"}} {
		if s := sim(p[0], p[1]); s < 0 || s > 1 {
			t.Errorf("sim(%q, %q) = %v out of range", p[0], p[1], s)
		}
	}
}
