// SPDX-License-Identifier: GPL-3.0-or-later

package listsync

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// TitleStats is what merging provider titles did.
type TitleStats struct {
	// Series is the number of series at least one provider knew.
	Series int
	// Titles is the number of synonyms the providers contributed (those a series already
	// had under another name are not counted).
	Titles int
	// Warning is why a provider could not contribute (its instance and the error); the
	// others were merged regardless. Empty when all went well.
	Warning string
}

// MergeTitles asks every metadata provider for the monitored series of the catalog, by
// their IDs in the namespaces the provider resolves, and stores the titles it knows as
// synonyms of the series with the provider's name as their provenance
// (store.SeriesTitle.Provider). Recognition reads them like any other synonym, so a show is
// found under every name any provider has for it. A provider that fails costs its own
// titles only: the ones it merged before stay until it answers again.
func (s *Syncer) MergeTitles(ctx context.Context, st *store.Store) (TitleStats, error) {
	var stats TitleStats
	if len(s.Metadata) == 0 {
		return stats, nil
	}
	series, err := st.ListSeries(ctx)
	if err != nil {
		return stats, err
	}
	ext, err := st.ListExternalIDs(ctx)
	if err != nil {
		return stats, err
	}
	idsOf := map[int64]provider.IDs{}
	for _, x := range ext {
		idsOf[x.SeriesID] = append(idsOf[x.SeriesID], provider.ExternalID{Namespace: provider.Namespace(x.Namespace), ID: x.ID})
	}
	all, err := st.ListAllTitles(ctx)
	if err != nil {
		return stats, err
	}
	// ownMain[provider] are the series whose main titles the provider itself supplied (it
	// looked up their media, or the list is the provider's service): nothing to ask for.
	ownMain := map[string]map[int64]bool{}
	for _, t := range all {
		if t.Kind == store.TitleMain && t.Provider != "" {
			if ownMain[t.Provider] == nil {
				ownMain[t.Provider] = map[int64]bool{}
			}
			ownMain[t.Provider][t.SeriesID] = true
		}
	}
	var warnings []string
	touched := map[int64]bool{}
	for _, mp := range s.Metadata {
		skip := ownMain[mp.Name()]
		ns := mp.Capabilities().Namespaces
		var ask []provider.ExternalID
		seen := map[provider.ExternalID]bool{}
		for _, sr := range series {
			if !sr.Monitored || skip[sr.ID] {
				continue
			}
			for _, id := range idsOf[sr.ID] {
				if slices.Contains(ns, id.Namespace) && !seen[id] {
					seen[id] = true
					ask = append(ask, id)
				}
			}
		}
		if len(ask) == 0 {
			continue
		}
		ms, err := mp.Lookup(ctx, ask)
		if err != nil {
			if ctx.Err() != nil {
				return stats, ctx.Err()
			}
			warnings = append(warnings, fmt.Sprintf("metadata %s: %v", mp.Name(), err))
			continue
		}
		byID := map[provider.ExternalID]*metadata.Media{}
		for i := range ms {
			for _, id := range ms[i].IDs {
				byID[id] = &ms[i]
			}
		}
		// Every series' own titles, except the ones this provider contributed earlier.
		have := map[int64][]string{}
		for _, t := range all {
			if t.Provider != mp.Name() || t.Kind != store.TitleSynonym {
				have[t.SeriesID] = append(have[t.SeriesID], t.Title)
			}
		}
		names := map[int64][]string{}
		for _, sr := range series {
			if !sr.Monitored || skip[sr.ID] {
				continue
			}
			if m := mediaOf(byID, idsOf[sr.ID], ns); m != nil {
				names[sr.ID] = []string{}
				for _, t := range m.Titles {
					names[sr.ID] = append(names[sr.ID], t.Text)
				}
			}
		}
		take := recognition.MergeCatalogNames(have, names)
		err = st.WithTx(ctx, func(tx *store.Tx) error {
			for id := range names {
				var ts []store.SeriesTitle
				for _, n := range take[id] {
					ts = append(ts, store.SeriesTitle{Title: n, Kind: store.TitleSynonym,
						Normalized: recognition.Normalize(n, recognition.LevelFull)})
				}
				if err := tx.ReplaceSynonymsOf(ctx, id, mp.Name(), ts); err != nil {
					return err
				}
				stats.Titles += len(ts)
				touched[id] = true
			}
			return nil
		})
		if err != nil {
			return stats, err
		}
	}
	stats.Series = len(touched)
	stats.Warning = strings.Join(warnings, "; ")
	return stats, nil
}

// mediaOf finds the provider's entry for a series: by the series' IDs in the provider's
// namespaces, first match in the order of ns (the provider's own namespace first).
func mediaOf(byID map[provider.ExternalID]*metadata.Media, ids provider.IDs, ns []provider.Namespace) *metadata.Media {
	for _, n := range ns {
		for _, id := range ids {
			if id.Namespace == n {
				if m := byID[id]; m != nil {
					return m
				}
			}
		}
	}
	return nil
}
