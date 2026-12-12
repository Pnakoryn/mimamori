// SPDX-License-Identifier: GPL-3.0-or-later

// Package franchise fetches and caches the AniList prequel chain of the catalog's series, for the entries the catalog does not hold itself.
package franchise

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	maxRounds = 20
	maxIDs    = 200
)

// Resolve walks the PREQUEL edges from the catalog series' relations, fetching every id that
// is neither a catalog series nor cached, and stores the result in anilist_media. An id
// AniList does not return is stored empty. A fetch error stops the walk; rows stored so far stay.
func Resolve(ctx context.Context, st *store.Store, fetch func(context.Context, []int64) ([]anilist.Media, error)) (fetched int, err error) {
	known := map[int64]bool{}
	eids, err := st.ListExternalIDs(ctx)
	if err != nil {
		return 0, err
	}
	for _, e := range eids {
		if id, err := strconv.ParseInt(e.ID, 10, 64); err == nil && e.Namespace == "anilist" {
			known[id] = true
		}
	}
	series, err := st.ListSeries(ctx)
	if err != nil {
		return 0, err
	}
	for _, s := range series {
		known[s.ID] = true
	}
	cached, err := st.ListAniListMedia(ctx)
	if err != nil {
		return 0, err
	}
	var next []int64
	for _, m := range cached {
		known[m.AniListID] = true
	}
	rels, err := st.ListAllRelations(ctx)
	if err != nil {
		return 0, err
	}
	for _, r := range rels {
		if r.Namespace == "anilist" && r.RelationType == "PREQUEL" {
			if id, err := strconv.ParseInt(r.RelatedID, 10, 64); err == nil {
				next = append(next, id)
			}
		}
	}
	// Prequels of cached rows that are still unknown (an earlier run hit the caps).
	for _, m := range cached {
		next = append(next, m.Prequels...)
	}
	for round := 0; round < maxRounds && fetched < maxIDs; round++ {
		var ids []int64
		for _, id := range next {
			if id > 0 && !known[id] && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			break
		}
		slices.Sort(ids)
		ids = ids[:min(len(ids), maxIDs-fetched)]
		got, ferr := fetch(ctx, ids)
		byID := map[int64]anilist.Media{}
		for _, m := range got {
			byID[m.ID] = m
		}
		now := time.Now()
		rows := make([]store.AniListMedia, 0, len(ids))
		next = nil
		for _, id := range ids {
			row := store.AniListMedia{AniListID: id, FetchedAt: now}
			if m, ok := byID[id]; ok {
				row.Format, row.SeasonYear = m.Format, m.SeasonYear
				row.TitleRomaji, row.TitleEnglish, row.TitleNative = m.Title.Romaji, m.Title.English, m.Title.Native
				for _, e := range m.Relations.Edges {
					if e.RelationType == "PREQUEL" && e.Node.ID > 0 {
						row.Prequels = append(row.Prequels, e.Node.ID)
					}
				}
			} else if ferr != nil {
				continue // the request failed: ask again next run
			}
			rows = append(rows, row)
			known[id] = true
			next = append(next, row.Prequels...)
		}
		if err := st.UpsertAniListMedia(ctx, rows); err != nil {
			return fetched, err
		}
		fetched += len(rows)
		if ferr != nil {
			return fetched, fmt.Errorf("franchise: fetch: %w", ferr)
		}
	}
	return fetched, nil
}
