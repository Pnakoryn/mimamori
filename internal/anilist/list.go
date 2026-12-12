// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"fmt"
)

const (
	// perChunk is the largest page size AniList accepts for MediaListCollection.
	perChunk  = 500
	maxChunks = 20 // safety net against a server that never clears hasNextChunk
)

// mediaFields is the selection of a Media in every query: what the catalog needs.
const mediaFields = `id idMal
          title { romaji english native }
          synonyms format status episodes
          nextAiringEpisode { episode airingAt }
          seasonYear startDate { year }
          coverImage { large }
          relations { edges { relationType node { id } } }`

const listQuery = `query ($userId: Int, $statuses: [MediaListStatus], $chunk: Int, $perChunk: Int) {
  MediaListCollection(userId: $userId, type: ANIME, status_in: $statuses, chunk: $chunk, perChunk: $perChunk) {
    hasNextChunk
    lists {
      entries {
        status
        progress
        media {
          ` + mediaFields + `
        }
      }
    }
  }
}`

// Entry is one list entry with its media, as returned by MediaListCollection.
type Entry struct {
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Media    Media  `json:"media"`
}

// Media is the subset of AniList's Media type the catalog needs.
type Media struct {
	ID    int64  `json:"id"`
	IDMal *int64 `json:"idMal"`
	Title struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Synonyms   []string `json:"synonyms"`
	Format     string   `json:"format"`
	Status     string   `json:"status"`
	Episodes   *int     `json:"episodes"`
	SeasonYear *int     `json:"seasonYear"`
	CoverImage struct {
		Large string `json:"large"`
	} `json:"coverImage"`
	StartDate struct {
		Year  *int `json:"year"`
		Month *int `json:"month"`
		Day   *int `json:"day"`
	} `json:"startDate"`
	NextAiringEpisode *struct {
		Episode  int   `json:"episode"`
		AiringAt int64 `json:"airingAt"`
	} `json:"nextAiringEpisode"`
	Relations struct {
		Edges []struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID int64 `json:"id"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"relations"`
}

// FetchList downloads the user's anime list for the given statuses, following
// chunks. An entry that appears in several lists (custom lists) is returned
// once. It costs one request per chunk of up to 500 entries.
func (c *Client) FetchList(ctx context.Context, userID int, statuses []string) ([]Entry, error) {
	var (
		out  []Entry
		seen = map[int64]bool{}
	)
	for chunk := 1; chunk <= maxChunks; chunk++ {
		var resp struct {
			Collection struct {
				HasNextChunk bool `json:"hasNextChunk"`
				Lists        []struct {
					Entries []Entry `json:"entries"`
				} `json:"lists"`
			} `json:"MediaListCollection"`
		}
		vars := map[string]any{"userId": userID, "statuses": statuses, "chunk": chunk, "perChunk": perChunk}
		if err := c.Do(ctx, listQuery, vars, &resp); err != nil {
			return nil, err
		}
		for _, l := range resp.Collection.Lists {
			for _, e := range l.Entries {
				if e.Media.ID == 0 || seen[e.Media.ID] {
					continue
				}
				seen[e.Media.ID] = true
				out = append(out, e)
			}
		}
		if !resp.Collection.HasNextChunk {
			return out, nil
		}
	}
	return nil, fmt.Errorf("anilist: list has more than %d chunks", maxChunks)
}

const mediaByIDsQuery = `query ($ids: [Int]) {
  Page(page: 1, perPage: 50) {
    media(id_in: $ids, type: ANIME) {
      id format seasonYear
      title { romaji english native }
      relations { edges { relationType node { id } } }
    }
  }
}`

// mediaBatch is the number of ids one MediaByIDs request asks for.
const mediaBatch = 50

// MediaByIDs fetches the media with the given ids, 50 per request. Ids AniList does not
// know are missing from the result. Only id, format, seasonYear, title and relations are set.
func (c *Client) MediaByIDs(ctx context.Context, ids []int64) ([]Media, error) {
	var out []Media
	for start := 0; start < len(ids); start += mediaBatch {
		batch := ids[start:min(start+mediaBatch, len(ids))]
		var resp struct {
			Page struct {
				Media []Media `json:"media"`
			} `json:"Page"`
		}
		if err := c.Do(ctx, mediaByIDsQuery, map[string]any{"ids": batch}, &resp); err != nil {
			return out, err
		}
		out = append(out, resp.Page.Media...)
	}
	return out, nil
}
