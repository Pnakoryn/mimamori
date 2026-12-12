// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// BlockedRelease is a release the owner blocked for one series (docs/DESIGN.md §4.2.9).
type BlockedRelease struct {
	SeriesID  int64
	InfoHash  string // lower-case hex
	Title     string
	BlockedAt time.Time
	BlockedBy string
}

// BlockRelease blocks a release for a series; blocking it again keeps the first row.
func (r *repo) BlockRelease(ctx context.Context, b BlockedRelease) error {
	_, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO blocked_releases (series_id, infohash, title, blocked_at, blocked_by)
		VALUES (?, ?, ?, ?, ?)`, b.SeriesID, strings.ToLower(b.InfoHash), b.Title, b.BlockedAt.Unix(), b.BlockedBy)
	if err != nil {
		return fmt.Errorf("store: block release %s of series %d: %w", b.InfoHash, b.SeriesID, err)
	}
	return nil
}

// UnblockRelease removes one block; ErrNotFound when the release was not blocked.
func (r *repo) UnblockRelease(ctx context.Context, seriesID int64, infoHash string) error {
	return r.mustAffect(ctx, `DELETE FROM blocked_releases WHERE series_id = ? AND infohash = ?`,
		seriesID, strings.ToLower(infoHash))
}

// ClearBlockedReleases removes every block of a series and returns how many there were.
func (r *repo) ClearBlockedReleases(ctx context.Context, seriesID int64) (int, error) {
	res, err := r.w.ExecContext(ctx, `DELETE FROM blocked_releases WHERE series_id = ?`, seriesID)
	if err != nil {
		return 0, fmt.Errorf("store: clear blocked releases of series %d: %w", seriesID, err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ListBlockedReleases returns the blocks of a series, newest first; seriesID 0 returns all.
func (r *repo) ListBlockedReleases(ctx context.Context, seriesID int64) ([]BlockedRelease, error) {
	q := `SELECT series_id, infohash, title, blocked_at, blocked_by FROM blocked_releases`
	var args []any
	if seriesID != 0 {
		q += ` WHERE series_id = ?`
		args = append(args, seriesID)
	}
	rows, err := r.r.QueryContext(ctx, q+` ORDER BY blocked_at DESC, infohash`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list blocked releases: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []BlockedRelease
	for rows.Next() {
		var (
			b  BlockedRelease
			at int64
		)
		if err := rows.Scan(&b.SeriesID, &b.InfoHash, &b.Title, &at, &b.BlockedBy); err != nil {
			return nil, fmt.Errorf("store: list blocked releases: %w", err)
		}
		b.BlockedAt = time.Unix(at, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// BlockedReleases returns every block, by series ID and info hash.
func (r *repo) BlockedReleases(ctx context.Context) (map[int64]map[string]BlockedRelease, error) {
	all, err := r.ListBlockedReleases(ctx, 0)
	if err != nil {
		return nil, err
	}
	out := map[int64]map[string]BlockedRelease{}
	for _, b := range all {
		if out[b.SeriesID] == nil {
			out[b.SeriesID] = map[string]BlockedRelease{}
		}
		out[b.SeriesID][b.InfoHash] = b
	}
	return out, nil
}
