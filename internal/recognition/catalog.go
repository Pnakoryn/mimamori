// SPDX-License-Identifier: GPL-3.0-or-later

package recognition

import (
	"context"
	"fmt"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/provider"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// Series is what the identification engine knows about one catalog entry.
type Series struct {
	// ID is the internal series ID.
	ID int64
	// IDs are its external IDs (anilist:..., mal:...), at most one per namespace. Without
	// any, ID is taken to be the AniList ID (hand-built catalogs in tests).
	IDs provider.IDs
	// Format is AniList's MediaFormat: TV, TV_SHORT, MOVIE, SPECIAL, OVA, ONA, MUSIC.
	Format string
	// Status is AniList's MediaStatus: FINISHED, RELEASING, NOT_YET_RELEASED, ...
	Status string
	// Episodes is the episode count, 0 when unknown.
	Episodes int
	// NextAiringEp is the next episode to air, 0 when nothing is scheduled.
	NextAiringEp int
	// Year is the season year, 0 when unknown.
	Year int
	// Titles are every searchable name with its kind (main, synonym, user, folder).
	Titles []Title
	// Sequels, Prequels and Parents are the related entries (SEQUEL, PREQUEL and PARENT
	// relations) by series ID. Entries that are not in the catalog have negative IDs
	// (Untracked for AniList entries).
	Sequels, Prequels, Parents []int64
}

// Title is one searchable name of a series.
type Title struct {
	Text string
	Kind store.TitleKind
}

// isEpisodic reports whether the format is a regular series that seasons count in.
func (s *Series) isEpisodic() bool {
	switch s.Format {
	case "TV", "TV_SHORT", "ONA", "":
		return true
	}
	return false
}

// maxEpisode is the highest episode number that can exist right now: the count for a
// finished show, the next airing episode for an airing one (it may be out a little early),
// and 0 (no limit) when neither is known.
func (s *Series) maxEpisode() int {
	switch {
	case s.Status == "RELEASING" && s.NextAiringEp > 0:
		return s.NextAiringEp
	case s.Status == "NOT_YET_RELEASED":
		if s.NextAiringEp > 0 {
			return s.NextAiringEp
		}
		return 0
	}
	return s.Episodes
}

// LoadCatalog reads every series with its titles, external IDs and SEQUEL/PREQUEL/PARENT
// relations from st. Relations name their target by external ID; LoadCatalog turns them
// into series IDs, or into negative IDs for entries the catalog does not have.
func LoadCatalog(ctx context.Context, st *store.Store) ([]Series, error) {
	rows, err := st.ListSeries(ctx)
	if err != nil {
		return nil, fmt.Errorf("recognition: load catalog: %w", err)
	}
	titles, err := st.ListAllTitles(ctx)
	if err != nil {
		return nil, fmt.Errorf("recognition: load catalog: %w", err)
	}
	rels, err := st.ListAllRelations(ctx)
	if err != nil {
		return nil, fmt.Errorf("recognition: load catalog: %w", err)
	}
	ids, err := st.ListExternalIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("recognition: load catalog: %w", err)
	}
	out := make([]Series, len(rows))
	byID := make(map[int64]*Series, len(rows))
	for i, r := range rows {
		s := Series{
			ID: r.ID, Format: r.Format, Status: r.AiringStatus,
			Episodes: deref(r.Episodes), NextAiringEp: deref(r.NextAiringEp), Year: deref(r.SeasonYear),
		}
		out[i] = s
		byID[r.ID] = &out[i]
	}
	ext := make(map[provider.ExternalID]int64, len(ids))
	for _, x := range ids {
		id := provider.ExternalID{Namespace: provider.Namespace(x.Namespace), ID: x.ID}
		ext[id] = x.SeriesID
		// One ID per namespace: the first one (a series the user merged may have two).
		if s := byID[x.SeriesID]; s != nil {
			if _, ok := s.IDs.Get(id.Namespace); !ok {
				s.IDs = append(s.IDs, id)
			}
		}
	}
	for _, t := range titles {
		if s := byID[t.SeriesID]; s != nil {
			s.Titles = append(s.Titles, Title{Text: t.Title, Kind: t.Kind})
		}
	}
	untracked := map[provider.ExternalID]int64{}
	target := func(rel store.Relation) int64 {
		id := provider.ExternalID{Namespace: provider.Namespace(rel.Namespace), ID: rel.RelatedID}
		if sid, ok := ext[id]; ok {
			return sid
		}
		if id.Namespace == provider.NSAniList {
			if n, err := strconv.Atoi(id.ID); err == nil && n > 0 {
				if s := byID[int64(n)]; s != nil && len(s.IDs) == 0 {
					return int64(n) // a catalog keyed by AniList ID (see Series.IDs)
				}
				return Untracked(n)
			}
		}
		if v, ok := untracked[id]; ok {
			return v
		}
		v := untrackedBase - int64(len(untracked))
		untracked[id] = v
		return v
	}
	for _, rel := range rels {
		s := byID[rel.SeriesID]
		if s == nil {
			continue
		}
		switch rel.RelationType {
		case "SEQUEL":
			s.Sequels = append(s.Sequels, target(rel))
		case "PREQUEL":
			s.Prequels = append(s.Prequels, target(rel))
		case "PARENT":
			s.Parents = append(s.Parents, target(rel))
		}
	}
	return out, nil
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
