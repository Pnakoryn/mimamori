// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/metadata"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

// lookupBatch is how many IDs one lookup request asks for: AniList's largest page.
const lookupBatch = 50

const lookupQuery = `query ($ids: [Int], $malIds: [Int], $perPage: Int) {
  Page(page: 1, perPage: $perPage) {
    media(id_in: $ids, idMal_in: $malIds, type: ANIME) {
      ` + mediaFields + `
    }
  }
}`

// searchPage is how many hits a title search asks for.
const searchPage = 10

const searchQuery = `query ($q: String, $perPage: Int) {
  Page(page: 1, perPage: $perPage) {
    media(search: $q, type: ANIME) {
      ` + mediaFields + `
    }
  }
}`

// metaProvider is AniList as a metadata.Provider over a Client.
type metaProvider struct {
	name string
	c    *Client
}

var (
	_ metadata.Provider = (*metaProvider)(nil)
	_ metadata.Searcher = (*metaProvider)(nil)
)

// Search finds anime by title, best match first. It needs no account token.
func (p *metaProvider) Search(ctx context.Context, query string) ([]metadata.Media, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var resp struct {
		Page struct {
			Media []Media `json:"media"`
		} `json:"Page"`
	}
	if err := p.c.Do(ctx, searchQuery, map[string]any{"q": query, "perPage": searchPage}, &resp); err != nil {
		return nil, err
	}
	var out []metadata.Media
	for _, am := range resp.Page.Media {
		if am.ID == 0 {
			continue
		}
		if m := toMedia(am); m.Check() == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func (p *metaProvider) Name() string                  { return p.name }
func (p *metaProvider) Namespace() provider.Namespace { return provider.NSAniList }

// Capabilities: AniList knows everything the catalog stores. Its own IDs come first, then
// MyAnimeList's (idMal).
func (p *metaProvider) Capabilities() metadata.Capabilities {
	return metadata.Capabilities{Search: true, Relations: true, Airing: true, Synonyms: true,
		Namespaces: []provider.Namespace{provider.NSAniList, provider.NSMAL}}
}

// Lookup resolves AniList and MyAnimeList IDs, 50 per request. IDs AniList does not know,
// malformed IDs and other namespaces are left out. Entries without a usable title are left
// out too: they could not be shown or matched anyway.
func (p *metaProvider) Lookup(ctx context.Context, ids []provider.ExternalID) ([]metadata.Media, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var anilistIDs, malIDs []int64
	for _, id := range ids {
		n, err := strconv.ParseInt(id.ID, 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		switch id.Namespace {
		case provider.NSAniList:
			anilistIDs = append(anilistIDs, n)
		case provider.NSMAL:
			malIDs = append(malIDs, n)
		default:
			// Other namespaces: AniList cannot look them up.
		}
	}
	var (
		out  []metadata.Media
		seen = map[int64]bool{}
	)
	for _, q := range []struct {
		variable string
		ids      []int64
	}{{"ids", anilistIDs}, {"malIds", malIDs}} {
		for start := 0; start < len(q.ids); start += lookupBatch {
			batch := q.ids[start:min(start+lookupBatch, len(q.ids))]
			var resp struct {
				Page struct {
					Media []Media `json:"media"`
				} `json:"Page"`
			}
			vars := map[string]any{q.variable: batch, "perPage": lookupBatch}
			if err := p.c.Do(ctx, lookupQuery, vars, &resp); err != nil {
				return nil, err
			}
			for _, am := range resp.Page.Media {
				if am.ID == 0 || seen[am.ID] {
					continue
				}
				seen[am.ID] = true
				if m := toMedia(am); m.Check() == nil {
					out = append(out, m)
				}
			}
		}
	}
	return out, nil
}
