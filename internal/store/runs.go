// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Run is one row of the runs history.
type Run struct {
	ID         int64
	Kind       string
	StartedAt  time.Time
	FinishedAt *time.Time // nil while running (or when the process died)
	DryRun     bool
	StatsJSON  string
	Error      string
}

// ListRuns returns the newest runs first, at most limit of them (all when limit <= 0).
func (r *repo) ListRuns(ctx context.Context, limit int) ([]Run, error) {
	q := `SELECT id, kind, started_at, finished_at, dry_run, stats_json, error FROM runs ORDER BY id DESC`
	var args []any
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Run
	for rows.Next() {
		var (
			run      Run
			started  int64
			finished sql.NullInt64
		)
		if err := rows.Scan(&run.ID, &run.Kind, &started, &finished, &run.DryRun, &run.StatsJSON, &run.Error); err != nil {
			return nil, fmt.Errorf("store: list runs: %w", err)
		}
		run.StartedAt = time.Unix(started, 0)
		if finished.Valid {
			t := time.Unix(finished.Int64, 0)
			run.FinishedAt = &t
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// LastRunStart returns when the newest finished run of one of kinds started; ok is false
// when there is none.
func (r *repo) LastRunStart(ctx context.Context, kinds ...string) (t time.Time, ok bool, err error) {
	if len(kinds) == 0 {
		return time.Time{}, false, nil
	}
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	var started sql.NullInt64
	err = r.r.QueryRowContext(ctx, `SELECT MAX(started_at) FROM runs
		WHERE finished_at IS NOT NULL AND kind IN (?`+strings.Repeat(", ?", len(kinds)-1)+`)`, args...).Scan(&started)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: last run: %w", err)
	}
	if !started.Valid {
		return time.Time{}, false, nil
	}
	return time.Unix(started.Int64, 0), true, nil
}

// InterruptRuns finishes every run that has no finished_at (the process ended during
// it) with the error msg, and returns how many there were.
func (r *repo) InterruptRuns(ctx context.Context, now time.Time, msg string) (int64, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE runs SET finished_at = ?, error = ? WHERE finished_at IS NULL`,
		now.Unix(), msg)
	if err != nil {
		return 0, fmt.Errorf("store: interrupt runs: %w", err)
	}
	return res.RowsAffected()
}

// PruneRuns deletes the finished runs that started before before, with their decisions,
// and returns how many runs were deleted.
func (r *repo) PruneRuns(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.w.ExecContext(ctx, `DELETE FROM runs WHERE finished_at IS NOT NULL AND started_at < ?`,
		before.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: prune runs: %w", err)
	}
	return res.RowsAffected()
}
