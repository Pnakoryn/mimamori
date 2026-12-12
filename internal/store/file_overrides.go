// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// FileOverrideKind is what the owner decided a library file is.
type FileOverrideKind string

const (
	// OverrideEpisode means the file is episode EpFrom..EpTo of SeriesID.
	OverrideEpisode FileOverrideKind = "episode"
	// OverrideExtra means the file is kept on disk, not tracked, not reported.
	OverrideExtra FileOverrideKind = "extra"
	// OverrideIgnore means not anime: not tracked, not reported.
	OverrideIgnore FileOverrideKind = "ignore"
)

// FileOverride is the by-hand choice for one file, keyed by its library-relative path.
type FileOverride struct {
	Path string
	Kind FileOverrideKind
	// SeriesID, EpFrom and EpTo are set for OverrideEpisode only.
	SeriesID     int64
	EpFrom, EpTo float64
	CreatedAt    time.Time
}

// SetFileOverride stores o, replacing the choice for the same path. An episode choice
// needs an existing series and 0 < EpFrom <= EpTo.
func (r *repo) SetFileOverride(ctx context.Context, o FileOverride) error {
	var series, from, to any
	switch o.Kind {
	case OverrideEpisode:
		if !(o.EpFrom > 0) || !(o.EpTo >= o.EpFrom) || math.IsInf(o.EpTo, 0) { // also rejects NaN
			return fmt.Errorf("store: file override %q: episodes %g-%g are not valid", o.Path, o.EpFrom, o.EpTo)
		}
		if _, err := r.GetSeries(ctx, o.SeriesID); errors.Is(err, ErrNotFound) {
			return fmt.Errorf("store: file override %q: series %d does not exist", o.Path, o.SeriesID)
		} else if err != nil {
			return err
		}
		series, from, to = o.SeriesID, o.EpFrom, o.EpTo
	case OverrideExtra, OverrideIgnore:
	default:
		return fmt.Errorf("store: file override %q: unknown kind %q", o.Path, o.Kind)
	}
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now()
	}
	_, err := r.w.ExecContext(ctx, `INSERT INTO file_overrides (path, kind, series_id, ep_from, ep_to, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET kind = excluded.kind, series_id = excluded.series_id,
			ep_from = excluded.ep_from, ep_to = excluded.ep_to, created_at = excluded.created_at`,
		o.Path, string(o.Kind), series, from, to, o.CreatedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("store: set file override: %w", err)
	}
	return nil
}

// DeleteFileOverride removes the choice for path; a path without one is not an error.
func (r *repo) DeleteFileOverride(ctx context.Context, path string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM file_overrides WHERE path = ?`, path); err != nil {
		return fmt.Errorf("store: delete file override: %w", err)
	}
	return nil
}

// ListFileOverrides returns every choice, by path.
func (r *repo) ListFileOverrides(ctx context.Context) (map[string]FileOverride, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT path, kind, series_id, ep_from, ep_to, created_at FROM file_overrides`)
	if err != nil {
		return nil, fmt.Errorf("store: list file overrides: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]FileOverride{}
	for rows.Next() {
		var o FileOverride
		var kind, at string
		var series sql.NullInt64
		var from, to sql.NullFloat64
		if err := rows.Scan(&o.Path, &kind, &series, &from, &to, &at); err != nil {
			return nil, fmt.Errorf("store: list file overrides: %w", err)
		}
		o.Kind, o.SeriesID, o.EpFrom, o.EpTo = FileOverrideKind(kind), series.Int64, from.Float64, to.Float64
		o.CreatedAt, _ = time.Parse(time.RFC3339, at)
		out[o.Path] = o
	}
	return out, rows.Err()
}
