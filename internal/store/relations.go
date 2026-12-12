// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"fmt"
)

// Relation links a series to a related entry (SEQUEL, PREQUEL, ...), named by its external
// ID (Namespace, RelatedID: "anilist", "154587"). The related entry need not be tracked.
type Relation struct {
	SeriesID     int64
	Namespace    string
	RelatedID    string
	RelationType string
}

// ReplaceRelations makes the relations of a series equal to rels (SeriesID is
// overridden). Use it inside WithTx to make the replacement atomic.
func (r *repo) ReplaceRelations(ctx context.Context, seriesID int64, rels []Relation) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM series_relations WHERE series_id = ?`, seriesID); err != nil {
		return fmt.Errorf("store: replace relations: %w", err)
	}
	for _, rel := range rels {
		if _, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO series_relations
			(series_id, namespace, related_id, relation_type) VALUES (?, ?, ?, ?)`,
			seriesID, rel.Namespace, rel.RelatedID, rel.RelationType); err != nil {
			return fmt.Errorf("store: replace relations: %w", err)
		}
	}
	return nil
}

// ListRelations returns the relations of one series.
func (r *repo) ListRelations(ctx context.Context, seriesID int64) ([]Relation, error) {
	return r.queryRelations(ctx, `WHERE series_id = ?`, seriesID)
}

// ListAllRelations returns every relation (for building the in-memory catalog).
func (r *repo) ListAllRelations(ctx context.Context) ([]Relation, error) {
	return r.queryRelations(ctx, ``)
}

// ListRelationsTo returns relations that point at an external ID (reverse lookup).
func (r *repo) ListRelationsTo(ctx context.Context, namespace, relatedID string) ([]Relation, error) {
	return r.queryRelations(ctx, `WHERE namespace = ? AND related_id = ?`, namespace, relatedID)
}

func (r *repo) queryRelations(ctx context.Context, where string, args ...any) ([]Relation, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, namespace, related_id, relation_type FROM series_relations `+
		where+` ORDER BY series_id, namespace, related_id, relation_type`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list relations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Relation
	for rows.Next() {
		var rel Relation
		if err := rows.Scan(&rel.SeriesID, &rel.Namespace, &rel.RelatedID, &rel.RelationType); err != nil {
			return nil, fmt.Errorf("store: list relations: %w", err)
		}
		out = append(out, rel)
	}
	return out, rows.Err()
}
