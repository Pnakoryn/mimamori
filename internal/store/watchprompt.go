// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DismissWatchPrompt records that the "finished watching" prompt of a series was dismissed
// at progress; it replaces an earlier dismissal.
func (r *repo) DismissWatchPrompt(ctx context.Context, seriesID int64, progress int) error {
	if _, err := r.w.ExecContext(ctx, `INSERT INTO watch_prompt_dismissed (series_id, progress) VALUES (?, ?)
		ON CONFLICT (series_id) DO UPDATE SET progress = excluded.progress`, seriesID, progress); err != nil {
		return fmt.Errorf("store: dismiss watch prompt of series %d: %w", seriesID, err)
	}
	return nil
}

// WatchPromptDismissedAt returns the progress at which the prompt of a series was
// dismissed; ok is false when it never was.
func (r *repo) WatchPromptDismissedAt(ctx context.Context, seriesID int64) (progress int, ok bool, err error) {
	err = r.r.QueryRowContext(ctx, `SELECT progress FROM watch_prompt_dismissed WHERE series_id = ?`, seriesID).Scan(&progress)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: watch prompt of series %d: %w", seriesID, err)
	}
	return progress, true, nil
}
