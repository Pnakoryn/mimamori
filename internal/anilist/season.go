// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Pnakoryn/mimamori/internal/metadata"
)

// seasonPages is how many pages of seasonPerPage a season lists: the 100 most popular.
const (
	seasonPages   = 2
	seasonPerPage = 50
)

const seasonQuery = `query ($season: MediaSeason, $year: Int, $page: Int) {
  Page(page: $page, perPage: 50) {
    pageInfo { hasNextPage }
    media(season: $season, seasonYear: $year, type: ANIME, isAdult: false, format_in: [TV, TV_SHORT, ONA, MOVIE], sort: POPULARITY_DESC) {
      ` + mediaFields + `
      startDate { year month day }
    }
  }
}`

var _ metadata.SeasonLister = (*metaProvider)(nil)

// Season lists the most popular entries of a season (WINTER, SPRING, SUMMER or FALL), at
// most 100, in AniList's popularity order. Entries that fail Media.Check are left out.
func (p *metaProvider) Season(ctx context.Context, season string, year int) ([]metadata.SeasonEntry, error) {
	if !slices.Contains([]string{"WINTER", "SPRING", "SUMMER", "FALL"}, season) {
		return nil, fmt.Errorf("anilist: unknown season %q", season)
	}
	var out []metadata.SeasonEntry
	for page := 1; page <= seasonPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var resp struct {
			Page struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Media []Media `json:"media"`
			} `json:"Page"`
		}
		vars := map[string]any{"season": season, "year": year, "page": page}
		if err := p.c.Do(ctx, seasonQuery, vars, &resp); err != nil {
			return nil, err
		}
		for _, am := range resp.Page.Media {
			m := toMedia(am)
			if am.ID == 0 || m.Check() != nil {
				continue
			}
			e := metadata.SeasonEntry{Media: m}
			d := am.StartDate
			if d.Year != nil && d.Month != nil && d.Day != nil {
				e.Start = time.Date(*d.Year, time.Month(*d.Month), *d.Day, 0, 0, 0, 0, time.UTC)
			}
			out = append(out, e)
		}
		if !resp.Page.PageInfo.HasNextPage {
			break
		}
	}
	return out, nil
}
