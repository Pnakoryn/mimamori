// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Inventory is the set of whole episodes on disk per series. ".5" episodes are not part
// of AniList's episode counts and are left out.
type Inventory map[int64][]int

// BuildInventory collects the episodes of present files.
func BuildInventory(files []store.LocalFile) Inventory {
	sets := map[int64]map[int]bool{}
	for _, f := range files {
		eps := f.WholeEpisodes()
		if len(eps) == 0 {
			continue
		}
		set := sets[*f.SeriesID]
		if set == nil {
			set = map[int]bool{}
			sets[*f.SeriesID] = set
		}
		for _, ep := range eps {
			set[ep] = true
		}
	}
	inv := make(Inventory, len(sets))
	for id, set := range sets {
		eps := make([]int, 0, len(set))
		for ep := range set {
			eps = append(eps, ep)
		}
		sort.Ints(eps)
		inv[id] = eps
	}
	return inv
}

// LoadInventory reads the inventory of every series from the store.
func LoadInventory(ctx context.Context, st *store.Store) (Inventory, error) {
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	return BuildInventory(files), nil
}

// FormatRanges writes sorted episodes as ranges: "1-12, 14".
func FormatRanges(eps []int) string {
	var parts []string
	for i := 0; i < len(eps); {
		k := i
		for k+1 < len(eps) && eps[k+1] == eps[k]+1 {
			k++
		}
		if k == i {
			parts = append(parts, strconv.Itoa(eps[i]))
		} else {
			parts = append(parts, strconv.Itoa(eps[i])+"-"+strconv.Itoa(eps[k]))
		}
		i = k + 1
	}
	return strings.Join(parts, ", ")
}
