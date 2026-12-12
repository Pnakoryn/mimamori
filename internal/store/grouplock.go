// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Origins of a group lock. OriginUnlocked marks a lock removed by hand: its group is ”
// and only SetGroupLock replaces it.
const (
	LockOriginSchedule = "schedule"
	LockOriginDownload = "download"
	LockOriginInferred = "inferred"
	LockOriginManual   = "manual"
	LockOriginUnlocked = "unlocked"
)

// GroupLock is the release group a series is locked to. Group is kept as parsed (for
// display); compare it with strings.EqualFold.
type GroupLock struct {
	SeriesID  int64
	Group     string
	Origin    string
	UpdatedAt time.Time
}

const groupLockCols = `series_id, group_name, origin, updated_at`

func scanGroupLock(row interface{ Scan(...any) error }) (GroupLock, error) {
	var (
		l       GroupLock
		updated int64
	)
	if err := row.Scan(&l.SeriesID, &l.Group, &l.Origin, &updated); err != nil {
		return GroupLock{}, err
	}
	l.UpdatedAt = time.Unix(updated, 0).UTC()
	return l, nil
}

// GroupLock returns the lock of a series, or ErrNotFound when it has no row.
func (r *repo) GroupLock(ctx context.Context, seriesID int64) (GroupLock, error) {
	l, err := scanGroupLock(r.r.QueryRowContext(ctx,
		`SELECT `+groupLockCols+` FROM series_group_lock WHERE series_id = ?`, seriesID))
	if errors.Is(err, sql.ErrNoRows) {
		return GroupLock{}, ErrNotFound
	}
	if err != nil {
		return GroupLock{}, fmt.Errorf("store: group lock %d: %w", seriesID, err)
	}
	return l, nil
}

// GroupLocks returns every lock row by series ID.
func (r *repo) GroupLocks(ctx context.Context) (map[int64]GroupLock, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+groupLockCols+` FROM series_group_lock`)
	if err != nil {
		return nil, fmt.Errorf("store: group locks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]GroupLock{}
	for rows.Next() {
		l, err := scanGroupLock(rows)
		if err != nil {
			return nil, fmt.Errorf("store: group locks: %w", err)
		}
		out[l.SeriesID] = l
	}
	return out, rows.Err()
}

// LockGroupIfUnset locks the series to group with the given origin only when it has no
// row, also not an 'unlocked' one. It reports whether it inserted.
func (r *repo) LockGroupIfUnset(ctx context.Context, seriesID int64, group, origin string, now time.Time) (bool, error) {
	res, err := r.w.ExecContext(ctx, `INSERT INTO series_group_lock (`+groupLockCols+`)
		VALUES (?, ?, ?, ?) ON CONFLICT(series_id) DO NOTHING`,
		seriesID, group, origin, now.Unix())
	if err != nil {
		return false, fmt.Errorf("store: lock group %d: %w", seriesID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: lock group %d: %w", seriesID, err)
	}
	return n > 0, nil
}

// SetGroupLock locks the series to group by hand (origin 'manual'), replacing any row.
func (r *repo) SetGroupLock(ctx context.Context, seriesID int64, group string, now time.Time) error {
	return r.replaceGroupLock(ctx, seriesID, group, LockOriginManual, now)
}

// UnlockGroup removes the lock by hand: the row becomes 'unlocked' with group ”.
func (r *repo) UnlockGroup(ctx context.Context, seriesID int64, now time.Time) error {
	return r.replaceGroupLock(ctx, seriesID, "", LockOriginUnlocked, now)
}

func (r *repo) replaceGroupLock(ctx context.Context, seriesID int64, group, origin string, now time.Time) error {
	_, err := r.w.ExecContext(ctx, `INSERT INTO series_group_lock (`+groupLockCols+`)
		VALUES (?, ?, ?, ?) ON CONFLICT(series_id) DO UPDATE SET
			group_name = excluded.group_name, origin = excluded.origin,
			updated_at = excluded.updated_at`,
		seriesID, group, origin, now.Unix())
	if err != nil {
		return fmt.Errorf("store: set group lock %d: %w", seriesID, err)
	}
	return nil
}

// EpisodeReleases counts the releases covering episode ep of the series and, of those, the
// ones of group (case-insensitive) that are not in downloads yet: the ones a locked series
// could still take.
func (r *repo) EpisodeReleases(ctx context.Context, seriesID int64, ep int, group string) (found, free int, err error) {
	err = r.r.QueryRowContext(ctx, `SELECT COUNT(*),
			COALESCE(SUM(lower(COALESCE(json_extract(parsed_json, '$.Group'), '')) = lower(?)
				AND NOT EXISTS (SELECT 1 FROM downloads d WHERE lower(d.infohash) = lower(releases.infohash))), 0)
		FROM releases WHERE series_id = ? AND ep_from <= ? AND COALESCE(ep_to, ep_from) >= ?`,
		group, seriesID, ep, ep).Scan(&found, &free)
	if err != nil {
		return 0, 0, fmt.Errorf("store: episode releases %d: %w", seriesID, err)
	}
	return found, free, nil
}

// EpisodeGroups returns the release groups (as parsed, sorted) that have a release
// covering episode ep of the series in releases.
func (r *repo) EpisodeGroups(ctx context.Context, seriesID int64, ep int) ([]string, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT DISTINCT COALESCE(json_extract(parsed_json, '$.Group'), '')
		FROM releases WHERE series_id = ? AND ep_from <= ? AND COALESCE(ep_to, ep_from) >= ?`, seriesID, ep, ep)
	if err != nil {
		return nil, fmt.Errorf("store: episode groups %d: %w", seriesID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, fmt.Errorf("store: episode groups %d: %w", seriesID, err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
