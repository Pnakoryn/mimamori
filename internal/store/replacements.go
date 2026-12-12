// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Replacement is an episode on disk the owner asked to replace with another release
// (docs/DESIGN.md §4.2.3). It lasts until the replacement download is over (the old
// file replaced or kept) or its pick is rejected.
type Replacement struct {
	SeriesID  int64
	Episode   int
	OldFileID int64
	OldPath   string
	// InfoHash is the release that produced the old file, blocked for the series; "" when
	// no download is recorded for the file.
	InfoHash    string
	RequestedAt time.Time
	RequestedBy string
}

// RequestReplacement stores a replacement request; asking again replaces the earlier one.
func (r *repo) RequestReplacement(ctx context.Context, x Replacement) error {
	_, err := r.w.ExecContext(ctx, `INSERT OR REPLACE INTO episode_replacements
		(series_id, episode, old_file_id, old_path, infohash, requested_at, requested_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		x.SeriesID, x.Episode, x.OldFileID, x.OldPath, strings.ToLower(x.InfoHash), x.RequestedAt.Unix(), x.RequestedBy)
	if err != nil {
		return fmt.Errorf("store: request replacement of episode %d of series %d: %w", x.Episode, x.SeriesID, err)
	}
	return nil
}

// EndReplacement removes the replacement request of an episode, if there is one.
func (r *repo) EndReplacement(ctx context.Context, seriesID int64, episode int) error {
	_, err := r.w.ExecContext(ctx, `DELETE FROM episode_replacements WHERE series_id = ? AND episode = ?`, seriesID, episode)
	if err != nil {
		return fmt.Errorf("store: end replacement of episode %d of series %d: %w", episode, seriesID, err)
	}
	return nil
}

// ListReplacements returns the replacement requests of the given series (all when none are
// given), by series and episode.
func (r *repo) ListReplacements(ctx context.Context, seriesIDs ...int64) ([]Replacement, error) {
	q := `SELECT series_id, episode, old_file_id, old_path, infohash, requested_at, requested_by FROM episode_replacements`
	args := make([]any, len(seriesIDs))
	if len(seriesIDs) > 0 {
		q += ` WHERE series_id IN (?` + strings.Repeat(", ?", len(seriesIDs)-1) + `)`
		for i, id := range seriesIDs {
			args[i] = id
		}
	}
	rows, err := r.r.QueryContext(ctx, q+` ORDER BY series_id, episode`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list replacements: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Replacement
	for rows.Next() {
		var (
			x  Replacement
			at int64
		)
		if err := rows.Scan(&x.SeriesID, &x.Episode, &x.OldFileID, &x.OldPath, &x.InfoHash, &at, &x.RequestedBy); err != nil {
			return nil, fmt.Errorf("store: list replacements: %w", err)
		}
		x.RequestedAt = time.Unix(at, 0).UTC()
		out = append(out, x)
	}
	return out, rows.Err()
}
