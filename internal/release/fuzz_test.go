// SPDX-License-Identifier: GPL-3.0-or-later

package release

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzParse checks that Parse never panics and that its output is well-formed for any
// input. Seeded with the golden corpus; run with
//
//	go test ./internal/release -run '^$' -fuzz FuzzParse -fuzztime 2m
func FuzzParse(f *testing.F) {
	for _, c := range loadCorpus(f) {
		f.Add(c.Name)
	}
	for _, s := range []string{"", "[", "((((", "]]]", "[a][b][c]", "S01E01-E", "第十话", "01~", "| / + -", "v2v2", "１２", "S99E9999-E9999v9"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		in := Parse(name)
		if in.Version < 1 {
			t.Errorf("Version = %d", in.Version)
		}
		if e := in.Episodes; e != nil && (e.First < 0 || e.Last < e.First) {
			t.Errorf("Episodes = %+v", *e)
		}
		if in.Season < 0 || in.Part < 0 || in.Resolution < 0 || in.Year < 0 {
			t.Errorf("negative field in %+v", in)
		}
		if in.Title != strings.TrimSpace(in.Title) {
			t.Errorf("Title %q has surrounding space", in.Title)
		}
		if utf8.ValidString(name) && !utf8.ValidString(in.Title) {
			t.Errorf("Title %q is not valid UTF-8", in.Title)
		}
		for _, w := range strings.Fields(in.Title) {
			if !strings.Contains(looseTitle(name), looseTitle(w)) {
				t.Errorf("Title %q: %q does not come from the name", in.Title, w)
			}
		}
	})
}
