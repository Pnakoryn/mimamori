// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ApprovalStatus is where a queued pick stands.
type ApprovalStatus string

// Approval statuses.
const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExpired  ApprovalStatus = "expired"
)

// decidedRetention is how long decided approvals are kept (ExpireApprovals).
const decidedRetention = 90 * 24 * time.Hour

// Approval is a pick that waits for the user's decision (docs/DESIGN.md §4.2.9).
type Approval struct {
	ID       int64
	SeriesID int64
	InfoHash string
	Title    string // the release title
	Link     string
	ViewURL  string
	Source   string
	Group    string
	Size     int64
	Seeders  int
	Batch    bool
	// Episodes are the wanted episodes the release covers; EpFrom and EpTo the range the
	// download records.
	Episodes     []int
	EpFrom, EpTo *int
	Reasons      []string
	RunID        int64
	Status       ApprovalStatus
	CreatedAt    time.Time
	ExpiresAt    time.Time
	DecidedAt    *time.Time
	DecidedBy    string
	Note         string
	// CreatedBy is who queued the pick: "run", "user" or "token:<name>" (ADR 0005 §5.1).
	CreatedBy string
	// Upgrade is set when the pick replaces a file on disk (docs/DESIGN.md §4.2.13).
	Upgrade *UpgradeSpec
	// Files is set when only some files of the torrent are downloaded; Size is then theirs.
	Files *FileSelection
}

const approvalCols = `id, series_id, infohash, title, link, view_url, source, grp, size, seeders, batch, episodes,
	ep_from, ep_to, reasons, run_id, status, created_at, expires_at, decided_at, decided_by, note, upgrade, created_by, files`

// InsertApproval stores a pending approval and returns its ID. CreatedAt defaults to now.
func (r *repo) InsertApproval(ctx context.Context, a Approval) (int64, error) {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	eps, err := json.Marshal(nonNil(a.Episodes))
	if err != nil {
		return 0, err
	}
	reasons, err := json.Marshal(nonNil(a.Reasons))
	if err != nil {
		return 0, err
	}
	if a.CreatedBy == "" {
		a.CreatedBy = "run"
	}
	var run any
	if a.RunID != 0 {
		run = a.RunID
	}
	up := ""
	if a.Upgrade != nil {
		b, err := json.Marshal(a.Upgrade)
		if err != nil {
			return 0, err
		}
		up = string(b)
	}
	files := ""
	if a.Files != nil {
		b, err := json.Marshal(a.Files)
		if err != nil {
			return 0, err
		}
		files = string(b)
	}
	res, err := r.w.ExecContext(ctx, `INSERT INTO approvals (series_id, infohash, title, link, view_url, source, grp,
		size, seeders, batch, episodes, ep_from, ep_to, reasons, run_id, status, created_at, expires_at, upgrade, created_by, files)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?, ?)`,
		a.SeriesID, a.InfoHash, a.Title, a.Link, a.ViewURL, a.Source, a.Group, a.Size, a.Seeders, a.Batch,
		string(eps), a.EpFrom, a.EpTo, string(reasons), run, a.CreatedAt.Unix(), a.ExpiresAt.Unix(), up, a.CreatedBy, files)
	if err != nil {
		return 0, fmt.Errorf("store: insert approval: %w", err)
	}
	return res.LastInsertId()
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// GetApproval returns one approval, or ErrNotFound.
func (r *repo) GetApproval(ctx context.Context, id int64) (Approval, error) {
	as, err := r.queryApprovals(ctx, `WHERE id = ?`, id)
	if err != nil {
		return Approval{}, err
	}
	if len(as) == 0 {
		return Approval{}, ErrNotFound
	}
	return as[0], nil
}

// ListApprovals returns the approvals with the given statuses (all when none is given):
// the pending ones first, oldest first, then the decided ones, newest first. At most
// limit are returned (all when limit <= 0).
func (r *repo) ListApprovals(ctx context.Context, limit int, statuses ...ApprovalStatus) ([]Approval, error) {
	where, args := "", []any{}
	if len(statuses) > 0 {
		marks := make([]string, len(statuses))
		for i, s := range statuses {
			marks[i] = "?"
			args = append(args, string(s))
		}
		where = "WHERE status IN (" + strings.Join(marks, ", ") + ")"
	}
	order := ` ORDER BY status <> 'pending', CASE WHEN status = 'pending' THEN id ELSE -id END`
	if limit > 0 {
		order += ` LIMIT ?`
		args = append(args, limit)
	}
	return r.queryApprovals(ctx, where+order, args...)
}

// CountPendingApprovals returns how many approvals are pending.
func (r *repo) CountPendingApprovals(ctx context.Context) (int, error) {
	var n int
	err := r.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE status = 'pending'`).Scan(&n)
	return n, err
}

func (r *repo) queryApprovals(ctx context.Context, tail string, args ...any) ([]Approval, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list approvals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Approval
	for rows.Next() {
		var (
			a                Approval
			eps, reasons     string
			run              sql.NullInt64
			created, expires int64
			decided          sql.NullInt64
			status           string
			epFrom, epTo     sql.NullInt64
			up, files        string
		)
		if err := rows.Scan(&a.ID, &a.SeriesID, &a.InfoHash, &a.Title, &a.Link, &a.ViewURL, &a.Source, &a.Group,
			&a.Size, &a.Seeders, &a.Batch, &eps, &epFrom, &epTo, &reasons, &run, &status, &created, &expires,
			&decided, &a.DecidedBy, &a.Note, &up, &a.CreatedBy, &files); err != nil {
			return nil, fmt.Errorf("store: scan approval: %w", err)
		}
		if err := json.Unmarshal([]byte(eps), &a.Episodes); err != nil {
			return nil, fmt.Errorf("store: approval %d episodes: %w", a.ID, err)
		}
		if err := json.Unmarshal([]byte(reasons), &a.Reasons); err != nil {
			return nil, fmt.Errorf("store: approval %d reasons: %w", a.ID, err)
		}
		if up != "" {
			a.Upgrade = &UpgradeSpec{}
			if err := json.Unmarshal([]byte(up), a.Upgrade); err != nil {
				return nil, fmt.Errorf("store: approval %d upgrade: %w", a.ID, err)
			}
		}
		if files != "" {
			a.Files = &FileSelection{}
			if err := json.Unmarshal([]byte(files), a.Files); err != nil {
				return nil, fmt.Errorf("store: approval %d files: %w", a.ID, err)
			}
		}
		if epFrom.Valid && epTo.Valid {
			f, t := int(epFrom.Int64), int(epTo.Int64)
			a.EpFrom, a.EpTo = &f, &t
		}
		a.RunID, a.Status = run.Int64, ApprovalStatus(status)
		a.CreatedAt, a.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		if decided.Valid {
			t := time.Unix(decided.Int64, 0)
			a.DecidedAt = &t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DecideApproval moves a pending approval that has not expired to status (approved or
// rejected), recording who decided and when. It reports false when the approval is not
// pending (decided already, expired) or does not exist, so a decision is made only once.
func (r *repo) DecideApproval(ctx context.Context, id int64, status ApprovalStatus, by string, now time.Time) (bool, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE approvals SET status = ?, decided_at = ?, decided_by = ?
		WHERE id = ? AND status = 'pending' AND expires_at > ?`, string(status), now.Unix(), by, id, now.Unix())
	if err != nil {
		return false, fmt.Errorf("store: decide approval %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetApprovalNote records what happened when an approved pick was carried out.
func (r *repo) SetApprovalNote(ctx context.Context, id int64, note string) error {
	_, err := r.w.ExecContext(ctx, `UPDATE approvals SET note = ? WHERE id = ?`, note, id)
	return err
}

// ExpireApprovals marks the pending approvals past their expiry as expired and deletes
// the decided ones older than 90 days. It returns how many expired.
func (r *repo) ExpireApprovals(ctx context.Context, now time.Time) (int, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE approvals SET status = 'expired', decided_at = ?, decided_by = 'expiry'
		WHERE status = 'pending' AND expires_at <= ?`, now.Unix(), now.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: expire approvals: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := r.w.ExecContext(ctx, `DELETE FROM approvals WHERE status <> 'pending' AND decided_at < ?`,
		now.Add(-decidedRetention).Unix()); err != nil {
		return int(n), fmt.Errorf("store: purge approvals: %w", err)
	}
	return int(n), nil
}

// ReopenApproval puts an approval that was approved but could not be carried out back to
// pending, with the error in its note.
func (r *repo) ReopenApproval(ctx context.Context, id int64, note string) error {
	_, err := r.w.ExecContext(ctx, `UPDATE approvals SET status = 'pending', decided_at = NULL, decided_by = '', note = ?
		WHERE id = ? AND status = 'approved'`, note, id)
	return err
}
