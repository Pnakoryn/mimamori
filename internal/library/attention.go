// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Attention: series whose episodes may be on disk without the scan being able to count
// them. Planning one of them as fully wanted would download again what the library has,
// so the wanted calculator wants nothing of them until the user maps the folder or adds
// an alias. A series needs attention when unknown episode files outside any mapped
// folder may be its own:
//   - they are in a folder whose name ties between it and other series (the folder's
//     candidates), or
//   - their folder is unmapped and its best guess is the series at AttentionConfidence or
//     more, or
//   - their own name's best guess is the series at AttentionConfidence or more.
//
// Files inside a mapped folder are not counted: the folder's series is known, and a file
// it cannot place is reported on its own.

// AttentionConfidence is the lowest best-guess confidence that makes unplaced files count
// against a series. It is the confidence of a tie (0.7): weaker guesses (fuzzy matches,
// names whose numbers do not fit) are reported as unknown files only.
const AttentionConfidence = 0.7

// Attention maps series IDs to the reasons they need attention.
type Attention map[int64][]string

// FindAttention works out the series that need attention from the scanner's folder and
// file rows.
func FindAttention(folders []store.LibraryFolder, files []store.LocalFile) Attention {
	byPath := make(map[string]*store.LibraryFolder, len(folders))
	for i := range folders {
		byPath[folders[i].Path] = &folders[i]
	}
	type place struct {
		series int64
		where  string // folder path, or the file's path when it is in no folder
	}
	counts := map[place]int{}
	alsoFits := map[place][]int64{}
	for _, f := range files {
		if f.Status != store.FileUnknown || f.FolderSeriesID != nil {
			continue
		}
		// The deepest folder row holding the file decides which folder it is in.
		var dir *store.LibraryFolder
		for p := path.Dir(f.Path); p != "." && p != "/" && dir == nil; p = path.Dir(p) {
			dir = byPath[p]
		}
		if dir != nil && dir.SeriesID != nil {
			continue
		}
		where := f.Path
		var guesses []int64
		if dir != nil {
			where = dir.Path
			guesses = append(guesses, dir.Candidates...)
			if dir.Suggestion != nil && dir.Confidence >= AttentionConfidence {
				guesses = append(guesses, *dir.Suggestion)
			}
		}
		if f.Suggestion != nil && f.Confidence >= AttentionConfidence {
			guesses = append(guesses, *f.Suggestion)
		}
		seen := map[int64]bool{}
		for _, id := range guesses {
			if seen[id] {
				continue
			}
			seen[id] = true
			p := place{id, where}
			counts[p]++
			if dir != nil && len(dir.Candidates) > 1 && alsoFits[p] == nil {
				for _, o := range dir.Candidates {
					if o != id {
						alsoFits[p] = append(alsoFits[p], o)
					}
				}
			}
		}
	}
	places := make([]place, 0, len(counts))
	for p := range counts {
		places = append(places, p)
	}
	sort.Slice(places, func(i, k int) bool {
		if places[i].series != places[k].series {
			return places[i].series < places[k].series
		}
		return places[i].where < places[k].where
	})
	out := Attention{}
	for _, p := range places {
		n := counts[p]
		msg := fmt.Sprintf("%d unplaced %s in %q may be episodes of this series", n, plural(n, "file", "files"), p.where)
		if o := alsoFits[p]; len(o) > 0 {
			ids := make([]string, len(o))
			for i, id := range o {
				ids[i] = strconv.FormatInt(id, 10)
			}
			msg += " (the folder name fits AniList " + strings.Join(ids, ", ") + " as well)"
		}
		out[p.series] = append(out[p.series], msg+"; map the folder to its series")
	}
	return out
}

// LoadAttention reads the series that need attention from the store.
func LoadAttention(ctx context.Context, st interface {
	ListLibraryFolders(ctx context.Context) ([]store.LibraryFolder, error)
	ListLocalFiles(ctx context.Context) ([]store.LocalFile, error)
}) (Attention, error) {
	folders, err := st.ListLibraryFolders(ctx)
	if err != nil {
		return nil, err
	}
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		return nil, err
	}
	return FindAttention(folders, files), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
