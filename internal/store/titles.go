// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
)

// TitleKind says where a series title came from.
type TitleKind string

// Title kinds.
const (
	TitleMain    TitleKind = "main"
	TitleSynonym TitleKind = "synonym"
	TitleUser    TitleKind = "user"
	TitleFolder  TitleKind = "folder"
)

// SeriesTitle is one searchable name of a series. Normalized is computed by the
// caller (the recognition package owns normalisation).
type SeriesTitle struct {
	SeriesID   int64
	Title      string
	Kind       TitleKind
	Normalized string
	// Provider is the metadata or list instance the title came from; empty for the user's
	// titles, folder names and titles stored before provenance existed.
	Provider string
}

// UpsertTitle inserts a title or updates its kind and normalized form.
func (r *repo) UpsertTitle(ctx context.Context, t SeriesTitle) error {
	_, err := r.w.ExecContext(ctx, `INSERT INTO series_titles (series_id, title, kind, normalized, provider)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(series_id, title) DO UPDATE SET kind = excluded.kind, normalized = excluded.normalized,
			provider = excluded.provider`,
		t.SeriesID, t.Title, string(t.Kind), t.Normalized, t.Provider)
	if err != nil {
		return fmt.Errorf("store: upsert title: %w", err)
	}
	return nil
}

// ReplaceTitles makes the titles of the given kind for a series equal to ts
// (every entry's SeriesID and Kind are overridden). Other kinds are untouched.
// Use it inside WithTx to make the replacement atomic.
func (r *repo) ReplaceTitles(ctx context.Context, seriesID int64, kind TitleKind, ts []SeriesTitle) error {
	if kind == TitleUser || kind == TitleFolder {
		return fmt.Errorf("store: replace titles: kind %q is not provider-owned", kind)
	}
	if _, err := r.w.ExecContext(ctx, `DELETE FROM series_titles WHERE series_id = ? AND kind = ?`,
		seriesID, string(kind)); err != nil {
		return fmt.Errorf("store: replace titles: %w", err)
	}
	for _, t := range ts {
		// A user or folder row with the same text stays as it is.
		if _, err := r.w.ExecContext(ctx, `INSERT INTO series_titles (series_id, title, kind, normalized, provider)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(series_id, title) DO UPDATE SET kind = excluded.kind, normalized = excluded.normalized,
				provider = excluded.provider
			WHERE series_titles.kind NOT IN (?, ?)`,
			seriesID, t.Title, string(kind), t.Normalized, t.Provider,
			string(TitleUser), string(TitleFolder)); err != nil {
			return fmt.Errorf("store: upsert title: %w", err)
		}
	}
	return nil
}

// DeleteTitle removes one title.
func (r *repo) DeleteTitle(ctx context.Context, seriesID int64, title string) error {
	return r.mustAffect(ctx, `DELETE FROM series_titles WHERE series_id = ? AND title = ?`, seriesID, title)
}

// ReplaceSynonymsOf replaces the synonyms a provider contributed to a series, leaving the
// synonyms other providers merged in. A synonym that
// is already another kind of title of the series (a main title, a user title) is not added.
// Use it inside WithTx.
func (r *repo) ReplaceSynonymsOf(ctx context.Context, seriesID int64, provider string, ts []SeriesTitle) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM series_titles WHERE series_id = ? AND kind = ? AND provider = ?`,
		seriesID, string(TitleSynonym), provider); err != nil {
		return fmt.Errorf("store: replace synonyms: %w", err)
	}
	for _, t := range ts {
		if _, err := r.w.ExecContext(ctx, `INSERT INTO series_titles (series_id, title, kind, normalized, provider)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(series_id, title) DO UPDATE SET provider = excluded.provider
			WHERE series_titles.kind = ?`,
			seriesID, t.Title, string(TitleSynonym), t.Normalized, provider, string(TitleSynonym)); err != nil {
			return fmt.Errorf("store: replace synonyms: %w", err)
		}
	}
	return nil
}

// ListTitles returns the titles of one series, ordered by title.
func (r *repo) ListTitles(ctx context.Context, seriesID int64) ([]SeriesTitle, error) {
	return r.queryTitles(ctx, `WHERE series_id = ?`, seriesID)
}

// ListAllTitles returns every title (for building the in-memory title index).
func (r *repo) ListAllTitles(ctx context.Context) ([]SeriesTitle, error) {
	return r.queryTitles(ctx, ``)
}

func (r *repo) queryTitles(ctx context.Context, where string, args ...any) ([]SeriesTitle, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, title, kind, normalized, provider FROM series_titles `+
		where+` ORDER BY series_id, title`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list titles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SeriesTitle
	for rows.Next() {
		var t SeriesTitle
		var kind string
		if err := rows.Scan(&t.SeriesID, &t.Title, &kind, &t.Normalized, &t.Provider); err != nil {
			return nil, fmt.Errorf("store: list titles: %w", err)
		}
		t.Kind = TitleKind(kind)
		out = append(out, t)
	}
	return out, rows.Err()
}
