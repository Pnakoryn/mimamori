// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// FirstAllocatedID is where internal series IDs start for series without a free AniList
// ID. AniList IDs are far below it, so an ID under it is never one handed out here.
const FirstAllocatedID int64 = 1_000_000_000

// ExternalID maps an ID at a list or metadata site (Namespace "anilist", "mal", ...) onto a
// series. Each external ID belongs to at most one series. Source says where the mapping
// came from (internal/idmap names them); Entry marks the series' own entry at a list (the
// list's ID of it) as opposed to a cross reference.
type ExternalID struct {
	Namespace string
	ID        string
	SeriesID  int64
	Source    string
	Entry     bool
	UpdatedAt time.Time
}

func (e ExternalID) String() string { return e.Namespace + ":" + e.ID }

// PickID returns the ID in namespace ns that a list write for a series uses: the series' own
// list entry (Entry), else the first one; ok is false when there is none.
func PickID(ids []ExternalID, ns string) (e ExternalID, ok bool) {
	for _, x := range ids {
		if x.Namespace != ns {
			continue
		}
		if x.Entry {
			return x, true
		}
		if !ok {
			e, ok = x, true
		}
	}
	return e, ok
}

const externalIDCols = `namespace, external_id, series_id, source, entry, updated_at`

func scanExternalIDs(rows *sql.Rows) ([]ExternalID, error) {
	defer func() { _ = rows.Close() }()
	var out []ExternalID
	for rows.Next() {
		var e ExternalID
		var at int64
		if err := rows.Scan(&e.Namespace, &e.ID, &e.SeriesID, &e.Source, &e.Entry, &at); err != nil {
			return nil, fmt.Errorf("store: list external IDs: %w", err)
		}
		e.UpdatedAt = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListExternalIDs returns every mapping, by series, namespace and ID.
func (r *repo) ListExternalIDs(ctx context.Context) ([]ExternalID, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+externalIDCols+` FROM external_ids
		ORDER BY series_id, namespace, external_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list external IDs: %w", err)
	}
	return scanExternalIDs(rows)
}

// ExternalIDsOf returns the external IDs of one series, by namespace and ID.
func (r *repo) ExternalIDsOf(ctx context.Context, seriesID int64) ([]ExternalID, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+externalIDCols+` FROM external_ids WHERE series_id = ?
		ORDER BY namespace, external_id`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("store: list external IDs: %w", err)
	}
	return scanExternalIDs(rows)
}

// SeriesOfExternalID returns the series an external ID is mapped to, or ErrNotFound.
func (r *repo) SeriesOfExternalID(ctx context.Context, namespace, id string) (int64, error) {
	e, err := r.GetExternalID(ctx, namespace, id)
	return e.SeriesID, err
}

// GetExternalID returns the mapping of an external ID, or ErrNotFound.
func (r *repo) GetExternalID(ctx context.Context, namespace, id string) (ExternalID, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+externalIDCols+` FROM external_ids WHERE namespace = ? AND external_id = ?`,
		namespace, id)
	if err != nil {
		return ExternalID{}, fmt.Errorf("store: external ID %s:%s: %w", namespace, id, err)
	}
	es, err := scanExternalIDs(rows)
	if err != nil {
		return ExternalID{}, err
	}
	if len(es) == 0 {
		return ExternalID{}, ErrNotFound
	}
	return es[0], nil
}

// PutExternalID maps e onto e.SeriesID (moving it if it was mapped elsewhere) and records
// its source and Entry. UpdatedAt is set to now.
func (r *repo) PutExternalID(ctx context.Context, e ExternalID) error {
	if e.Namespace == "" || e.ID == "" || e.SeriesID == 0 {
		return fmt.Errorf("store: incomplete external ID %+v", e)
	}
	_, err := r.w.ExecContext(ctx, `INSERT INTO external_ids (`+externalIDCols+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(namespace, external_id) DO UPDATE SET series_id = excluded.series_id,
			source = excluded.source, entry = excluded.entry, updated_at = excluded.updated_at`,
		e.Namespace, e.ID, e.SeriesID, e.Source, e.Entry, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("store: put external ID %s: %w", e, err)
	}
	return nil
}

// DeleteExternalID removes a mapping.
func (r *repo) DeleteExternalID(ctx context.Context, namespace, id string) error {
	return r.mustAffect(ctx, `DELETE FROM external_ids WHERE namespace = ? AND external_id = ?`, namespace, id)
}

// NewSeriesID returns the ID for a new series: its AniList ID when it has one (anilistID >
// 0) and no series has that ID, otherwise the next ID from FirstAllocatedID on.
func (r *repo) NewSeriesID(ctx context.Context, anilistID int64) (int64, error) {
	if anilistID > 0 && anilistID < FirstAllocatedID {
		var n int
		if err := r.w.QueryRowContext(ctx, `SELECT COUNT(*) FROM series WHERE id = ?`, anilistID).Scan(&n); err != nil {
			return 0, fmt.Errorf("store: new series ID: %w", err)
		}
		if n == 0 {
			return anilistID, nil
		}
	}
	var top sql.NullInt64
	if err := r.w.QueryRowContext(ctx, `SELECT MAX(id) FROM series WHERE id >= ?`, FirstAllocatedID).Scan(&top); err != nil {
		return 0, fmt.Errorf("store: new series ID: %w", err)
	}
	if !top.Valid {
		return FirstAllocatedID, nil
	}
	return top.Int64 + 1, nil
}

// ConflictKind says how a mapping claim disagrees with the stored mapping.
type ConflictKind string

// Conflict kinds (id_conflicts.kind).
const (
	// ConflictTaken: the external ID is mapped to another series.
	ConflictTaken ConflictKind = "taken"
	// ConflictDiffers: the series already has another ID of the namespace.
	ConflictDiffers ConflictKind = "differs"
)

// ConflictStatus is where a conflict stands.
type ConflictStatus string

// Conflict statuses.
const (
	ConflictOpen      ConflictStatus = "open"
	ConflictResolved  ConflictStatus = "resolved"
	ConflictDismissed ConflictStatus = "dismissed"
)

// IDConflict is a mapping claim that does not fit: the claim (by Source) puts
// Namespace:ExternalID with SeriesID. For ConflictTaken the ID is mapped to OtherSeriesID;
// for ConflictDiffers SeriesID has OtherID in the namespace (OtherSeriesID is 0). Hold
// marks a possible duplicate: while the conflict is open neither series is planned.
type IDConflict struct {
	ID            int64
	Kind          ConflictKind
	Namespace     string
	ExternalID    string
	SeriesID      int64
	OtherSeriesID int64
	OtherID       string
	Source        string
	Hold          bool
	Detail        string
	Status        ConflictStatus
	Resolution    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Series returns the series the conflict concerns (one or two).
func (c IDConflict) Series() []int64 {
	if c.OtherSeriesID != 0 && c.OtherSeriesID != c.SeriesID {
		return []int64{c.SeriesID, c.OtherSeriesID}
	}
	return []int64{c.SeriesID}
}

const conflictCols = `id, kind, namespace, external_id, series_id, other_series_id, other_id, source, hold,
	detail, status, resolution, created_at, updated_at`

func scanConflict(row interface{ Scan(...any) error }) (IDConflict, error) {
	var c IDConflict
	var kind, status string
	var created, updated int64
	if err := row.Scan(&c.ID, &kind, &c.Namespace, &c.ExternalID, &c.SeriesID, &c.OtherSeriesID, &c.OtherID,
		&c.Source, &c.Hold, &c.Detail, &status, &c.Resolution, &created, &updated); err != nil {
		return IDConflict{}, err
	}
	c.Kind, c.Status = ConflictKind(kind), ConflictStatus(status)
	c.CreatedAt, c.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return c, nil
}

// RecordIDConflict stores a conflict, or refreshes the same one (kind, ID, both series)
// when it is known: a dismissed conflict stays dismissed, a resolved one that comes back
// opens again. It returns the stored row.
func (r *repo) RecordIDConflict(ctx context.Context, c IDConflict) (IDConflict, error) {
	now := time.Now().Unix()
	_, err := r.w.ExecContext(ctx, `INSERT INTO id_conflicts (kind, namespace, external_id, series_id,
			other_series_id, other_id, source, hold, detail, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?)
		ON CONFLICT(kind, namespace, external_id, series_id, other_series_id) DO UPDATE SET
			other_id = excluded.other_id, source = excluded.source, hold = excluded.hold,
			detail = excluded.detail, updated_at = excluded.updated_at,
			status = CASE status WHEN 'resolved' THEN 'open' ELSE status END,
			resolution = CASE status WHEN 'resolved' THEN '' ELSE resolution END`,
		string(c.Kind), c.Namespace, c.ExternalID, c.SeriesID, c.OtherSeriesID, c.OtherID, c.Source, c.Hold,
		c.Detail, now, now)
	if err != nil {
		return IDConflict{}, fmt.Errorf("store: record ID conflict: %w", err)
	}
	out, err := scanConflict(r.w.QueryRowContext(ctx, `SELECT `+conflictCols+` FROM id_conflicts
		WHERE kind = ? AND namespace = ? AND external_id = ? AND series_id = ? AND other_series_id = ?`,
		string(c.Kind), c.Namespace, c.ExternalID, c.SeriesID, c.OtherSeriesID))
	if err != nil {
		return IDConflict{}, fmt.Errorf("store: record ID conflict: %w", err)
	}
	return out, nil
}

// ListIDConflicts returns the conflicts with the given status ("" = all), oldest first.
func (r *repo) ListIDConflicts(ctx context.Context, status ConflictStatus) ([]IDConflict, error) {
	q, args := `SELECT `+conflictCols+` FROM id_conflicts`, []any{}
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, string(status))
	}
	rows, err := r.r.QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list ID conflicts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []IDConflict
	for rows.Next() {
		c, err := scanConflict(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list ID conflicts: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetIDConflict returns one conflict, or ErrNotFound.
func (r *repo) GetIDConflict(ctx context.Context, id int64) (IDConflict, error) {
	c, err := scanConflict(r.r.QueryRowContext(ctx, `SELECT `+conflictCols+` FROM id_conflicts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return IDConflict{}, ErrNotFound
	}
	if err != nil {
		return IDConflict{}, fmt.Errorf("store: get ID conflict %d: %w", id, err)
	}
	return c, nil
}

// SetIDConflictStatus closes (or reopens) a conflict with a note on what was done.
func (r *repo) SetIDConflictStatus(ctx context.Context, id int64, status ConflictStatus, resolution string) error {
	return r.mustAffect(ctx, `UPDATE id_conflicts SET status = ?, resolution = ?, updated_at = ? WHERE id = ?`,
		string(status), resolution, time.Now().Unix(), id)
}

// HeldSeries returns the series that open holding conflicts keep from being planned, with
// a reason each.
func (r *repo) HeldSeries(ctx context.Context) (map[int64][]string, error) {
	cs, err := r.ListIDConflicts(ctx, ConflictOpen)
	if err != nil {
		return nil, err
	}
	out := map[int64][]string{}
	for _, c := range cs {
		if !c.Hold {
			continue
		}
		for _, sid := range c.Series() {
			out[sid] = append(out[sid], "ID conflict #"+strconv.FormatInt(c.ID, 10)+": "+c.Detail+
				"; merge the series or keep them apart")
		}
	}
	return out, nil
}

// RejectExternalID records that an external ID does not belong to a series: the mapping
// never puts it back there.
func (r *repo) RejectExternalID(ctx context.Context, namespace, id string, seriesID int64) error {
	_, err := r.w.ExecContext(ctx, `INSERT OR IGNORE INTO external_id_rejections
		(namespace, external_id, series_id, created_at) VALUES (?, ?, ?, ?)`,
		namespace, id, seriesID, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("store: reject external ID: %w", err)
	}
	return nil
}

// Rejection is an external ID the user detached from a series.
type Rejection struct {
	Namespace string
	ID        string
	SeriesID  int64
}

// ListRejections returns every rejected mapping.
func (r *repo) ListRejections(ctx context.Context) ([]Rejection, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT namespace, external_id, series_id FROM external_id_rejections
		ORDER BY series_id, namespace, external_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list rejections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Rejection
	for rows.Next() {
		var x Rejection
		if err := rows.Scan(&x.Namespace, &x.ID, &x.SeriesID); err != nil {
			return nil, fmt.Errorf("store: list rejections: %w", err)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
