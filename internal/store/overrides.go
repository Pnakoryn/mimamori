// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
	"time"
)

// PinKind says what a pin's key identifies.
type PinKind string

// Pin kinds.
const (
	PinInfoHash PinKind = "infohash"
	PinPrefix   PinKind = "prefix"
)

// Pin forces releases to one series: a release with the info hash (PinInfoHash) or whose
// normalised title starts with the key (PinPrefix).
type Pin struct {
	ID        int64
	Kind      PinKind
	Key       string
	SeriesID  int64
	CreatedAt time.Time
}

// IgnorePattern is a regular expression for release names that must not be matched.
// SeriesID 0 applies to every release.
type IgnorePattern struct {
	ID       int64
	SeriesID int64
	Pattern  string
}

// AddPin stores a pin, replacing the series of an existing pin with the same key.
func (r *repo) AddPin(ctx context.Context, p Pin, now time.Time) error {
	_, err := r.w.ExecContext(ctx, `INSERT INTO pins (kind, key, series_id, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(kind, key) DO UPDATE SET series_id = excluded.series_id`,
		string(p.Kind), p.Key, p.SeriesID, now.Unix())
	if err != nil {
		return fmt.Errorf("store: add pin: %w", err)
	}
	return nil
}

// DeletePin removes the pin with the given kind and key.
func (r *repo) DeletePin(ctx context.Context, kind PinKind, key string) error {
	return r.mustAffect(ctx, `DELETE FROM pins WHERE kind = ? AND key = ?`, string(kind), key)
}

// ListPins returns every pin, ordered by kind and key.
func (r *repo) ListPins(ctx context.Context) ([]Pin, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT id, kind, key, series_id, created_at FROM pins ORDER BY kind, key`)
	if err != nil {
		return nil, fmt.Errorf("store: list pins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Pin
	for rows.Next() {
		var p Pin
		var kind string
		var created int64
		if err := rows.Scan(&p.ID, &kind, &p.Key, &p.SeriesID, &created); err != nil {
			return nil, fmt.Errorf("store: list pins: %w", err)
		}
		p.Kind, p.CreatedAt = PinKind(kind), time.Unix(created, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddIgnorePattern stores an ignore pattern; adding an existing one is a no-op.
func (r *repo) AddIgnorePattern(ctx context.Context, seriesID int64, pattern string) error {
	_, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO ignore_patterns (series_id, pattern) VALUES (?, ?)`,
		seriesID, pattern)
	if err != nil {
		return fmt.Errorf("store: add ignore pattern: %w", err)
	}
	return nil
}

// DeleteIgnorePattern removes an ignore pattern.
func (r *repo) DeleteIgnorePattern(ctx context.Context, seriesID int64, pattern string) error {
	return r.mustAffect(ctx, `DELETE FROM ignore_patterns WHERE series_id = ? AND pattern = ?`, seriesID, pattern)
}

// ListIgnorePatterns returns every ignore pattern, global ones first.
func (r *repo) ListIgnorePatterns(ctx context.Context) ([]IgnorePattern, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT id, series_id, pattern FROM ignore_patterns ORDER BY series_id, pattern`)
	if err != nil {
		return nil, fmt.Errorf("store: list ignore patterns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []IgnorePattern
	for rows.Next() {
		var p IgnorePattern
		if err := rows.Scan(&p.ID, &p.SeriesID, &p.Pattern); err != nil {
			return nil, fmt.Errorf("store: list ignore patterns: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddSeriesQuery stores an extra search query for a series; an existing one is a no-op.
func (r *repo) AddSeriesQuery(ctx context.Context, seriesID int64, query string) error {
	_, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO series_queries (series_id, query) VALUES (?, ?)`,
		seriesID, query)
	if err != nil {
		return fmt.Errorf("store: add series query: %w", err)
	}
	return nil
}

// DeleteSeriesQuery removes an extra search query.
func (r *repo) DeleteSeriesQuery(ctx context.Context, seriesID int64, query string) error {
	return r.mustAffect(ctx, `DELETE FROM series_queries WHERE series_id = ? AND query = ?`, seriesID, query)
}

// ListSeriesQueries returns the extra search queries of one series.
func (r *repo) ListSeriesQueries(ctx context.Context, seriesID int64) ([]string, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT query FROM series_queries WHERE series_id = ? ORDER BY query`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("store: list series queries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			return nil, fmt.Errorf("store: list series queries: %w", err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
