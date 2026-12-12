// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AniListMedia is a cached AniList entry outside the catalog. A row with empty
// fields records an id AniList did not return.
type AniListMedia struct {
	AniListID    int64
	Format       string
	SeasonYear   *int
	TitleRomaji  string
	TitleEnglish string
	TitleNative  string
	Prequels     []int64
	FetchedAt    time.Time
}

// UpsertAniListMedia stores the rows (FetchedAt is set to now when zero).
func (r *repo) UpsertAniListMedia(ctx context.Context, rows []AniListMedia) error {
	for _, m := range rows {
		at := m.FetchedAt
		if at.IsZero() {
			at = time.Now()
		}
		var pre string
		for i, id := range m.Prequels {
			if i > 0 {
				pre += ","
			}
			pre += fmt.Sprint(id)
		}
		if _, err := r.w.ExecContext(ctx, `INSERT INTO anilist_media
			(anilist_id, format, season_year, title_romaji, title_english, title_native, prequels, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(anilist_id) DO UPDATE SET format = excluded.format, season_year = excluded.season_year,
				title_romaji = excluded.title_romaji, title_english = excluded.title_english,
				title_native = excluded.title_native, prequels = excluded.prequels, fetched_at = excluded.fetched_at`,
			m.AniListID, m.Format, m.SeasonYear, m.TitleRomaji, m.TitleEnglish, m.TitleNative, pre,
			at.UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("store: upsert anilist media %d: %w", m.AniListID, err)
		}
	}
	return nil
}

// ListAniListMedia returns every cached row by AniList id.
func (r *repo) ListAniListMedia(ctx context.Context) ([]AniListMedia, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT anilist_id, format, season_year, title_romaji, title_english,
		title_native, prequels, fetched_at FROM anilist_media ORDER BY anilist_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list anilist media: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AniListMedia
	for rows.Next() {
		var m AniListMedia
		var pre, at string
		if err := rows.Scan(&m.AniListID, &m.Format, &m.SeasonYear, &m.TitleRomaji, &m.TitleEnglish,
			&m.TitleNative, &pre, &at); err != nil {
			return nil, fmt.Errorf("store: list anilist media: %w", err)
		}
		for _, f := range strings.Split(pre, ",") {
			if id, err := strconv.ParseInt(f, 10, 64); err == nil {
				m.Prequels = append(m.Prequels, id)
			}
		}
		m.FetchedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, m)
	}
	return out, rows.Err()
}
