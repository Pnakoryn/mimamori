// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AuditEntry is one row of the audit log: a write through the UI, the API, MCP or the
// CLI, or a refusal (a wrong scope or the rate limit). Reads are not recorded.
type AuditEntry struct {
	ID     int64
	At     time.Time
	Actor  string
	Via    string
	Action string
	Target string
	Args   json.RawMessage
	Result string
	Detail string
}

// AuditFilter narrows a ListAudit query. An empty string, a zero Since or a zero
// BeforeID means "any"; a Limit <= 0 means "no limit". The prefixes are literal.
type AuditFilter struct {
	Actor        string
	ActorPrefix  string // e.g. "token:" for every API token
	Via          string
	ActionPrefix string
	Since        time.Time
	BeforeID     int64 // only entries older than this ID: the next page after it
	Limit        int
}

// RecordAudit appends one entry to the audit log.
func (r *repo) RecordAudit(ctx context.Context, e AuditEntry) error {
	args := "{}"
	if len(e.Args) > 0 {
		args = string(e.Args)
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO audit_log (at, actor, via, action, target, args, result, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At.Unix(), e.Actor, e.Via, e.Action, e.Target, args, e.Result, e.Detail); err != nil {
		return fmt.Errorf("store: record audit: %w", err)
	}
	return nil
}

// ListAudit returns the newest entries first, at most f.Limit of them (all when it is
// <= 0), narrowed by the filter.
func (r *repo) ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	q := `SELECT id, at, actor, via, action, target, args, result, detail FROM audit_log`
	var (
		conds []string
		args  []any
	)
	if f.Actor != "" {
		conds = append(conds, "actor = ?")
		args = append(args, f.Actor)
	}
	if f.ActorPrefix != "" {
		conds = append(conds, "substr(actor, 1, length(?)) = ?")
		args = append(args, f.ActorPrefix, f.ActorPrefix)
	}
	if f.Via != "" {
		conds = append(conds, "via = ?")
		args = append(args, f.Via)
	}
	if f.ActionPrefix != "" {
		// A literal prefix, not a pattern: LIKE and GLOB would read % _ * ? [ in a
		// caller's prefix as wildcards (and LIKE ignores case).
		conds = append(conds, "substr(action, 1, length(?)) = ?")
		args = append(args, f.ActionPrefix, f.ActionPrefix)
	}
	if f.Since != (time.Time{}) {
		conds = append(conds, "at >= ?")
		args = append(args, f.Since.Unix())
	}
	if f.BeforeID > 0 {
		conds = append(conds, "id < ?")
		args = append(args, f.BeforeID)
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY id DESC"
	if f.Limit > 0 {
		q += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := r.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEntry
	for rows.Next() {
		var (
			e   AuditEntry
			at  int64
			arg string
		)
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.Via, &e.Action, &e.Target, &arg, &e.Result, &e.Detail); err != nil {
			return nil, fmt.Errorf("store: list audit: %w", err)
		}
		e.At = time.Unix(at, 0).UTC()
		e.Args = json.RawMessage(arg)
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneAudit deletes the entries recorded before before and returns how many there were.
func (r *repo) PruneAudit(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.w.ExecContext(ctx, `DELETE FROM audit_log WHERE at < ?`, before.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: prune audit: %w", err)
	}
	return res.RowsAffected()
}
