// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import "strings"

// MergeNames returns the names of an entry that a series can take over from a metadata
// provider: those whose normalised form is not one of the series' own titles (have) and
// that the provider does not repeat. Order is kept. Several providers' titles are merged by
// feeding each one's result back as have.
func MergeNames(have []string, names []string) []string {
	taken := make(map[string]bool, len(have)+len(names))
	for _, h := range have {
		taken[Normalize(h, LevelFull)] = true
	}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		key := Normalize(n, LevelFull)
		if n == "" || key == "" || taken[key] {
			continue
		}
		taken[key] = true
		out = append(out, n)
	}
	return out
}

// MergeCatalogNames decides which names each series takes over from a provider when many
// series are merged at once. have holds every series' own titles, names the provider's
// candidates. A name is taken only when it is unique: no other series has it among its
// titles and the provider does not offer it to another series too. A name shared by
// two series (a franchise's common title, "Fate/Zero" and its recap) would make both
// ambiguous, and recognition would decline the match. The result keeps the order of names.
func MergeCatalogNames(have, names map[int64][]string) map[int64][]string {
	owners := map[string]map[int64]bool{}
	claim := func(id int64, text string) {
		key := Normalize(text, LevelFull)
		if key == "" {
			return
		}
		if owners[key] == nil {
			owners[key] = map[int64]bool{}
		}
		owners[key][id] = true
	}
	for id, ts := range have {
		for _, t := range ts {
			claim(id, t)
		}
	}
	for id, ts := range names {
		for _, t := range ts {
			claim(id, t)
		}
	}
	out := map[int64][]string{}
	for id, ts := range names {
		for _, n := range MergeNames(have[id], ts) {
			if len(owners[Normalize(n, LevelFull)]) == 1 {
				out[id] = append(out[id], n)
			}
		}
	}
	return out
}
