// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Variants of the same sequel title must collide at the lookup level.
func TestNormalizeVariantsCollide(t *testing.T) {
	groups := [][]string{
		{"Title 2nd Season", "Title Season 2", "Title S2", "Title II", "Title Second Season", "Title 2", "Title (TV) 2"},
		{"Hunter x Hunter", "Hunter×Hunter", "HUNTER x HUNTER", "Hunter × Hunter"},
		{"Fate/Zero", "Fate Zero", "Fate꞉Zero", "FATE/ZERO"},
		{"Tom & Jerry", "Tom and Jerry", "The Tom and Jerry"},
		{"Ōoku", "Ouoku", "OUOKU"},
		{"Title OVA", "Title OAD", "Title OAV"},
	}
	for _, g := range groups {
		want := Normalize(g[0], LevelLookup)
		for _, s := range g[1:] {
			if got := Normalize(s, LevelLookup); got != want {
				t.Errorf("Normalize(%q) = %q, want %q (same as %q)", s, got, want, g[0])
			}
		}
	}
}

func TestNormalizeIdempotent(t *testing.T) {
	for _, in := range []string{
		"iDOLM@STER", "Re:Zero 2nd Season", "Steins;Gate 0", "Mob Psycho 100 III",
		"Ōkami-san (TV)", "Title [BD] (2019)", "進撃の巨人 Season 3",
	} {
		for _, lv := range []Level{LevelMinimal, LevelTrigrams, LevelLookup, LevelFull} {
			once := Normalize(in, lv)
			if twice := Normalize(once, lv); twice != once {
				t.Errorf("Normalize not idempotent for %q at %v: %q -> %q", in, lv, once, twice)
			}
		}
	}
}

// The release parser corpus is a ready supply of real titles: normalising them must not
// panic, must be idempotent and must never leave separators in a lookup key.
func TestNormalizeCorpusTitles(t *testing.T) {
	files, err := filepath.Glob("../../testdata/releases/*.json")
	if err != nil || len(files) == 0 {
		t.Skip("no corpus files found")
	}
	n := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var entries []struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(data, &entries); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, e := range entries {
			n++
			key := Normalize(e.Title, LevelFull)
			if again := Normalize(key, LevelFull); again != key {
				t.Errorf("%q: not idempotent: %q -> %q", e.Title, key, again)
			}
			for _, r := range key {
				if isSeparator(r) {
					t.Errorf("%q: key %q contains separator %q", e.Title, key, r)
					break
				}
			}
		}
	}
	if n == 0 {
		t.Error("corpus held no titles")
	}
}

func TestTrigrams(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a", []string{"a"}},
		{"ab", []string{"ab"}},
		{"abc", []string{"abc"}},
		{"abcd", []string{"abc", "bcd"}},
		{"a b c", []string{"a b", " b ", "b c"}},
		{"aaaa", []string{"aaa"}},
		{"ababab", []string{"aba", "bab"}},
		{"進撃の巨人", []string{"進撃の", "撃の巨", "の巨人"}},
	}
	for _, tt := range tests {
		if got := Trigrams(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Trigrams(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTrigramSimilarity(t *testing.T) {
	tests := []struct {
		a, b string
		want float64
	}{
		{"", "", 0},
		{"abc", "", 0},
		{"abcd", "abcd", 1},
		{"abcd", "wxyz", 0},
		{"abcd", "abce", 0.5},
	}
	for _, tt := range tests {
		if got := TrigramSimilarity(tt.a, tt.b); got != tt.want {
			t.Errorf("TrigramSimilarity(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
	if s := TrigramSimilarity(Normalize("Steins;Gate", LevelTrigrams), Normalize("Steins Gate 0", LevelTrigrams)); s <= 0.5 {
		t.Errorf("expected close titles to be similar, got %v", s)
	}
}

func TestLevelString(t *testing.T) {
	for l, want := range map[Level]string{LevelMinimal: "minimal", LevelTrigrams: "trigrams", LevelLookup: "lookup", LevelFull: "full", 42: "unknown"} {
		if got := l.String(); got != want {
			t.Errorf("Level(%d).String() = %q, want %q", l, got, want)
		}
	}
}

func TestFoldUnicodeInvalidUTF8(t *testing.T) {
	done := make(chan string, 1)
	go func() { done <- foldUnicode("Frieren \xff\xfe\xe3\x81 Ⅻ \xc0\x80") }()
	select {
	case got := <-done:
		if !utf8.ValidString(got) {
			t.Errorf("foldUnicode returned invalid UTF-8: %q", got)
		}
		if !strings.Contains(got, "�") {
			t.Errorf("foldUnicode dropped the U+FFFD replacement: %q", got)
		}
		if want := foldUnicode(strings.ToValidUTF8("Frieren \xff\xfe\xe3\x81 Ⅻ \xc0\x80", "�")); got != want {
			t.Errorf("foldUnicode = %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("foldUnicode did not return")
	}
}
