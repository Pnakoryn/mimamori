// SPDX-License-Identifier: GPL-3.0-or-later

// Package idmap is the cross-provider ID mapping: it puts the IDs a list or metadata
// provider gives an entry (anilist:154587, mal:52991, ...) onto the core's own series ID,
// using the provider data, anime-relations' MyAnimeList|Kitsu|AniList columns and an
// offline mapping database, and reports what does not fit instead of merging or splitting
// series silently. docs/DESIGN.md §4.3 and docs/adr/0002 describe the model.
package idmap
