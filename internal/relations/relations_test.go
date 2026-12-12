// SPDX-License-Identifier: GPL-3.0-or-later

package relations

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, s string) *Table {
	t.Helper()
	tab, err := Parse(strings.NewReader("::meta\n- version: 1.0.0\n- last_modified: 2020-01-01\n::rules\n" + s))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return tab
}

func TestRedirect(t *testing.T) {
	tab := mustParse(t, `
# comment
- 1|2|100:14-26 -> 1|2|200:1-13
- 1|2|300:13-24 -> ~|~|400:1-12!
- 1|2|500:13 -> 1|2|600:1
- 1|2|700:25-28 -> 1|2|~:1-4
- 1|2|800:51-? -> 1|2|900:1-?
- 1|2|?:1 -> 1|2|1001:1
- 1|2|1100:3 -> 1|2|?:1
- 1|2|1200:5-6 -> 1|2|1300:~
`)
	if tab.Len() != 7 {
		t.Fatalf("rules = %d, want 7 (unknown AniList IDs skipped, ! expanded)", tab.Len())
	}
	tests := []struct {
		name           string
		id, ep         int
		wantID, wantEp int
		ok             bool
	}{
		{"range start", 100, 14, 200, 1, true},
		{"range middle", 100, 20, 200, 7, true},
		{"range end", 100, 26, 200, 13, true},
		{"below range", 100, 13, 100, 13, false},
		{"above range", 100, 27, 100, 27, false},
		{"unknown id", 999, 1, 999, 1, false},
		{"bang source", 300, 13, 400, 1, true},
		{"bang dest self-redirect", 400, 5, 400, 5, true},
		{"bang dest outside", 400, 13, 400, 13, false},
		{"single episode", 500, 13, 600, 1, true},
		{"single episode miss", 500, 14, 500, 14, false},
		{"tilde dest id (same as source)", 700, 26, 700, 2, true},
		{"open range", 800, 60, 900, 10, true},
		{"open range start", 800, 51, 900, 1, true},
		{"unknown anilist source skipped", 1001, 1, 1001, 1, false},
		{"unknown anilist dest skipped", 1100, 3, 1100, 3, false},
		{"tilde dest range", 1200, 6, 1300, 6, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, ep, ok := tab.Redirect(tc.id, tc.ep)
			if id != tc.wantID || ep != tc.wantEp || ok != tc.ok {
				t.Errorf("Redirect(%d,%d) = %d,%d,%v; want %d,%d,%v", tc.id, tc.ep, id, ep, ok, tc.wantID, tc.wantEp, tc.ok)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, s := range []string{
		"- garbage\n",
		"- 1|2:1 -> 1|2|3:1\n",
		"- 1|2|3:x -> 1|2|4:1\n",
		"- 1|2|3:5-2 -> 1|2|4:1\n",
		"- 1|2|abc:1 -> 1|2|4:1\n",
		"stray\n",
	} {
		if _, err := Parse(strings.NewReader("::rules\n" + s)); err == nil {
			t.Errorf("Parse(%q) = nil error", s)
		}
	}
}

func TestEmbeddedSnapshot(t *testing.T) {
	tab, err := Embedded()
	if err != nil {
		t.Fatalf("snapshot has parse errors: %v", err)
	}
	if tab.Len() < 400 {
		t.Errorf("only %d rules parsed from snapshot", tab.Len())
	}
	if tab.Meta.Version == "" || tab.Meta.LastModified == "" {
		t.Errorf("meta not parsed: %+v", tab.Meta)
	}
	// 86 -> 86 2nd Season (AniList 116589 -> 131586), with "!" self-redirect.
	if id, ep, ok := tab.Redirect(116589, 13); !ok || id != 131586 || ep != 2 {
		t.Errorf("Redirect(116589,13) = %d,%d,%v", id, ep, ok)
	}
	if id, ep, ok := tab.Redirect(131586, 3); !ok || id != 131586 || ep != 3 {
		t.Errorf("self redirect = %d,%d,%v", id, ep, ok)
	}
}

func TestInto(t *testing.T) {
	tab := mustParse(t, `
# Show -> ~ 2nd Season
- 1|2|100:14-26 -> 1|2|200:1-13!
# Show 2nd Season -> Show 2nd Season Part 2
- 1|2|200:14-25 -> 1|2|300:1-12!
# Show -> ~ 2nd Season Part 2
- 1|2|100:27-38 -> 1|2|300:1-12
- 1|2|700:25-28 -> 1|2|~:1-4
- 1|2|800:1-5 -> 1|2|900:1-5
- 1|2|800:1-10 -> 1|2|950:1-10

- 1|2|810:20-30 -> 1|2|950:1-11
`)
	tests := []struct {
		name     string
		dest, ep int
		want     []Hop
	}{
		{"one source", 200, 20, []Hop{{SrcID: 100, SrcTitle: "Show", Episode: 7}}},
		{"two sources, one range each", 300, 20, []Hop{{SrcID: 200, SrcTitle: "Show 2nd Season", Episode: 7}}},
		{"other source", 300, 30, []Hop{{SrcID: 100, SrcTitle: "Show", Episode: 4}}},
		{"outside every range", 200, 40, nil},
		{"self-redirect is not a source", 200, 5, nil},
		{"same-entry renumbering is left to Redirect", 700, 26, nil},
		{"a source whose first rule leads elsewhere", 950, 3, nil},
		{"rule without comment", 950, 25, []Hop{{SrcID: 810, Episode: 6}}},
		{"unknown destination", 999, 1, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tab.Into(tc.dest, tc.ep)
			if len(got) != len(tc.want) {
				t.Fatalf("Into(%d,%d) = %+v, want %+v", tc.dest, tc.ep, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("Into(%d,%d)[%d] = %+v, want %+v", tc.dest, tc.ep, i, got[i], tc.want[i])
				}
			}
		})
	}
	var nilTable *Table
	if got := nilTable.Into(1, 1); got != nil {
		t.Errorf("nil table: %+v", got)
	}
}

func TestIntoEmbedded(t *testing.T) {
	tab, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	// Re:Zero: SubsPlease numbers on from season 1 (AniList 21355) into the 4th season.
	got := tab.Into(189046, 80)
	if len(got) != 1 || got[0].SrcID != 21355 || got[0].Episode != 14 ||
		got[0].SrcTitle != "Re:Zero kara Hajimeru Isekai Seikatsu" {
		t.Errorf("Into(189046, 80) = %+v", got)
	}
}
