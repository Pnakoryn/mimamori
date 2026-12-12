// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"os"
	"sort"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// hardlinkReason starts the reason of a file that is a second name of another file.
const hardlinkReason = "hard link of "

// dedupe makes every group of names for one file (hard links, as the organise step makes
// next to a seeding original) count once: the best name keeps its result and the others are
// ignored with the reason, so the same episode is neither listed twice nor reported twice
// when its name is unknown. The best name is one that was placed, then the shallowest path
// (the organised name sits in the series folder, the original in the torrent's folder),
// then the first in path order.
func (r *scan) dedupe() {
	// Hard links have the same size: only compare files within a size class.
	bySize := map[int64][]string{}
	for p, st := range r.infos {
		if _, ok := r.outFiles[p]; ok {
			bySize[st.Size()] = append(bySize[st.Size()], p)
		}
	}
	for _, paths := range bySize {
		if len(paths) < 2 {
			continue
		}
		sort.Strings(paths)
		var groups [][]string
	next:
		for _, p := range paths {
			for i, g := range groups {
				if os.SameFile(r.infos[g[0]], r.infos[p]) {
					groups[i] = append(g, p)
					continue next
				}
			}
			groups = append(groups, []string{p})
		}
		for _, g := range groups {
			if len(g) > 1 {
				r.collapse(g)
			}
		}
	}
}

// collapse keeps the best name of a group of links and ignores the rest.
func (r *scan) collapse(names []string) {
	rank := func(p string) int {
		if r.outFiles[p].Status == store.FilePresent {
			return 0
		}
		return 1
	}
	sort.SliceStable(names, func(i, k int) bool {
		a, b := names[i], names[k]
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra < rb
		}
		return strings.Count(a, "/") < strings.Count(b, "/")
	})
	keep := names[0]
	for _, p := range names[1:] {
		f := r.outFiles[p]
		reason := hardlinkReason + keep + " (counted once)"
		if f.Status == store.FileIgnored && !strings.HasPrefix(f.Reason, hardlinkReason) {
			continue // already not an episode for another reason
		}
		if f.Status == store.FileIgnored && f.Reason == reason {
			continue
		}
		f.Status, f.Reason = store.FileIgnored, reason
		f.SeriesID, f.EpFrom, f.EpTo, f.Suggestion = nil, nil, nil, nil
		r.outFiles[p] = f
		r.changed[p] = true
	}
}
