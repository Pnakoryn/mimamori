// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
)

// GroupPriority ranks a release group. Rank 1 is the most preferred. SeriesID 0 is the
// global list; any other value is an override for that series.
type GroupPriority struct {
	Group    string
	Rank     int
	SeriesID int64
}

// ReplaceGroupPriority makes the list for seriesID (0 = global) equal to groups, ranked
// 1..n in the given order. Duplicate names keep their first (best) rank. Use it inside
// WithTx to make the replacement atomic.
func (r *repo) ReplaceGroupPriority(ctx context.Context, seriesID int64, groups []string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM group_priority WHERE scope_series_id = ?`, seriesID); err != nil {
		return fmt.Errorf("store: replace group priority: %w", err)
	}
	for i, g := range groups {
		if _, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO group_priority
			(group_name, rank, scope_series_id) VALUES (?, ?, ?)`, g, i+1, seriesID); err != nil {
			return fmt.Errorf("store: replace group priority: %w", err)
		}
	}
	return nil
}

// ListGroupPriority returns every entry, global list first, then per series, each by rank.
func (r *repo) ListGroupPriority(ctx context.Context) ([]GroupPriority, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT group_name, rank, scope_series_id FROM group_priority
		ORDER BY scope_series_id, rank, group_name`)
	if err != nil {
		return nil, fmt.Errorf("store: list group priority: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []GroupPriority
	for rows.Next() {
		var g GroupPriority
		if err := rows.Scan(&g.Group, &g.Rank, &g.SeriesID); err != nil {
			return nil, fmt.Errorf("store: list group priority: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
