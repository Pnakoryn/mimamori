// SPDX-License-Identifier: GPL-3.0-or-later

package metadatatest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// Fake is an in-memory metadata provider of the AniList namespace with every capability.
// It resolves any namespace its entries have IDs in. Safe for concurrent use.
type Fake struct {
	mu          sync.Mutex
	media       []metadata.Media
	unavailable bool
}

var _ metadata.Searcher = (*Fake)(nil)

// NewFake returns a Fake holding media.
func NewFake(media ...metadata.Media) *Fake { return &Fake{media: media} }

// SetUnavailable makes every call fail (or succeed again).
func (f *Fake) SetUnavailable(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unavailable = v
}

// Name implements metadata.Provider.
func (f *Fake) Name() string { return "fake" }

// Namespace implements metadata.Provider.
func (f *Fake) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities implements metadata.Provider.
func (f *Fake) Capabilities() metadata.Capabilities {
	return metadata.Capabilities{Search: true, Relations: true, Airing: true, Synonyms: true,
		Namespaces: []provider.Namespace{provider.NSAniList, provider.NSMAL}}
}

func (f *Fake) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.unavailable {
		return errors.New("fake metadata: unavailable")
	}
	return nil
}

// Lookup implements metadata.Provider.
func (f *Fake) Lookup(ctx context.Context, ids []provider.ExternalID) ([]metadata.Media, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return nil, err
	}
	var out []metadata.Media
	for _, m := range f.media {
		if slices.ContainsFunc(ids, func(id provider.ExternalID) bool {
			v, ok := m.IDs.Get(id.Namespace)
			return ok && v == id.ID
		}) {
			out = append(out, m)
		}
	}
	return out, nil
}

// Search implements metadata.Searcher: entries with a title containing query, ignoring case.
func (f *Fake) Search(ctx context.Context, query string) ([]metadata.Media, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.ready(ctx); err != nil {
		return nil, err
	}
	var out []metadata.Media
	for _, m := range f.media {
		if slices.ContainsFunc(m.Titles, func(t metadata.Title) bool {
			return strings.Contains(strings.ToLower(t.Text), strings.ToLower(query))
		}) {
			out = append(out, m)
		}
	}
	return out, nil
}

// Sample returns two related entries: Sousou no Frieren (anilist:154587, mal:52991) and its
// sequel (anilist:182255).
func Sample() []metadata.Media {
	return []metadata.Media{
		{
			ID:  provider.ExternalID{Namespace: provider.NSAniList, ID: "154587"},
			IDs: provider.IDs{{Namespace: provider.NSAniList, ID: "154587"}, {Namespace: provider.NSMAL, ID: "52991"}},
			Titles: []metadata.Title{{Text: "Sousou no Frieren", Kind: metadata.TitleRomaji},
				{Text: "Frieren: Beyond Journey's End", Kind: metadata.TitleEnglish},
				{Text: "葬送のフリーレン", Kind: metadata.TitleNative},
				{Text: "Frieren at the Funeral", Kind: metadata.TitleSynonym}},
			Format: metadata.FormatTV, Status: metadata.StatusFinished, Episodes: 28, Year: 2023,
			Relations: []metadata.Relation{{Type: metadata.RelationSequel,
				Target: provider.ExternalID{Namespace: provider.NSAniList, ID: "182255"}}},
		},
		{
			ID:     provider.ExternalID{Namespace: provider.NSAniList, ID: "182255"},
			IDs:    provider.IDs{{Namespace: provider.NSAniList, ID: "182255"}},
			Titles: []metadata.Title{{Text: "Sousou no Frieren 2nd Season", Kind: metadata.TitleRomaji}},
			Format: metadata.FormatTV, Status: metadata.StatusReleasing, Year: 2026,
			NextAiring: &metadata.Airing{Episode: 3, At: time.Unix(1_800_000_000, 0)},
			Relations: []metadata.Relation{{Type: metadata.RelationPrequel,
				Target: provider.ExternalID{Namespace: provider.NSAniList, ID: "154587"}}},
		},
	}
}

// FakeSeason is a metadata.SeasonLister that returns Entries, or Err when set.
type FakeSeason struct {
	Entries []metadata.SeasonEntry
	Err     error
}

var _ metadata.SeasonLister = (*FakeSeason)(nil)

// Name implements metadata.Provider.
func (f *FakeSeason) Name() string { return "fakeseason" }

// Namespace implements metadata.Provider.
func (f *FakeSeason) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities implements metadata.Provider.
func (f *FakeSeason) Capabilities() metadata.Capabilities {
	return metadata.Capabilities{Namespaces: []provider.Namespace{provider.NSAniList}}
}

// Lookup implements metadata.Provider: it knows nothing.
func (f *FakeSeason) Lookup(context.Context, []provider.ExternalID) ([]metadata.Media, error) {
	return nil, nil
}

// Season implements metadata.SeasonLister.
func (f *FakeSeason) Season(context.Context, string, int) ([]metadata.SeasonEntry, error) {
	return f.Entries, f.Err
}
