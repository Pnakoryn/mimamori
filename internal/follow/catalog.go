// SPDX-License-Identifier: GPL-3.0-or-later

package follow

// CatalogResult is a show found by the metadata search.
type CatalogResult struct {
	AniListID    *int64   `json:"anilist_id"`
	Title        string   `json:"title"`
	TitleEnglish string   `json:"title_english,omitempty"`
	Format       string   `json:"format,omitempty"`
	SeasonYear   int      `json:"season_year,omitempty"`
	Episodes     int      `json:"episodes,omitempty"`
	AiringStatus string   `json:"airing_status,omitempty"`
	InLibrary    *int64   `json:"in_library"`
	FollowedBy   []string `json:"followed_by"`
}
