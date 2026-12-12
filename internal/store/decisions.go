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

// Verdicts stored in decisions.verdict.
const (
	VerdictPicked   = "picked"
	VerdictRejected = "rejected"
	VerdictSkipped  = "skipped"
)

// Decision is what a run decided about one release, with the reasons.
type Decision struct {
	RunID    int64
	InfoHash string
	SeriesID *int64 // nil when the release was not identified
	Verdict  string // VerdictPicked, VerdictRejected or VerdictSkipped
	Reasons  []string
}

// StartRun records the start of a run and returns its ID.
func (r *repo) StartRun(ctx context.Context, kind string, dryRun bool, now time.Time) (int64, error) {
	res, err := r.w.ExecContext(ctx, `INSERT INTO runs (kind, started_at, dry_run) VALUES (?, ?, ?)`,
		kind, now.Unix(), dryRun)
	if err != nil {
		return 0, fmt.Errorf("store: start run: %w", err)
	}
	return res.LastInsertId()
}

// FinishRun stamps the end of a run with its stats (JSON-encoded) and error text.
func (r *repo) FinishRun(ctx context.Context, id int64, now time.Time, stats any, runErr string) error {
	b, err := json.Marshal(stats)
	if err != nil {
		return fmt.Errorf("store: finish run: %w", err)
	}
	return r.mustAffect(ctx, `UPDATE runs SET finished_at = ?, stats_json = ?, error = ? WHERE id = ?`,
		now.Unix(), string(b), runErr, id)
}

// SaveDecisions writes ds, replacing earlier decisions of the same run about the same
// release. Use it inside WithTx for a whole batch.
func (r *repo) SaveDecisions(ctx context.Context, ds []Decision) error {
	for _, d := range ds {
		reasons := d.Reasons
		if reasons == nil {
			reasons = []string{}
		}
		b, err := json.Marshal(reasons)
		if err != nil {
			return fmt.Errorf("store: save decision: %w", err)
		}
		if _, err := r.w.ExecContext(ctx, `INSERT INTO decisions (run_id, infohash, series_id, verdict, reasons_json)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(run_id, infohash) DO UPDATE SET series_id = excluded.series_id,
				verdict = excluded.verdict, reasons_json = excluded.reasons_json`,
			d.RunID, d.InfoHash, d.SeriesID, d.Verdict, string(b)); err != nil {
			return fmt.Errorf("store: save decision %q: %w", d.InfoHash, err)
		}
	}
	return nil
}

// ListDecisions returns the decisions of one run, by info hash.
func (r *repo) ListDecisions(ctx context.Context, runID int64) ([]Decision, error) {
	return r.queryDecisions(ctx, `WHERE run_id = ? ORDER BY infohash`, runID)
}

// RunPick is a release a run picked, with what recognition found for it.
type RunPick struct {
	InfoHash     string
	Title        string
	SeriesID     *int64
	EpFrom, EpTo *int
}

// ListRunPicks returns the releases one run picked, by title. It reads the primary key
// prefix (run_id) with the verdict picked only: no per-series scan.
func (r *repo) ListRunPicks(ctx context.Context, runID int64) ([]RunPick, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT d.infohash, COALESCE(rel.title, ''), d.series_id, rel.ep_from, rel.ep_to
		FROM decisions d LEFT JOIN releases rel ON rel.infohash = d.infohash
		WHERE d.run_id = ? AND d.verdict = ? ORDER BY rel.title, d.infohash`, runID, VerdictPicked)
	if err != nil {
		return nil, fmt.Errorf("store: list run picks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RunPick
	for rows.Next() {
		var (
			p        RunPick
			ser      sql.NullInt64
			from, to sql.NullInt64
		)
		if err := rows.Scan(&p.InfoHash, &p.Title, &ser, &from, &to); err != nil {
			return nil, fmt.Errorf("store: list run picks: %w", err)
		}
		p.SeriesID = nullInt64(ser)
		if from.Valid && to.Valid {
			f, t := int(from.Int64), int(to.Int64)
			p.EpFrom, p.EpTo = &f, &t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListReleaseDecisions returns every decision about one release, newest run first.
func (r *repo) ListReleaseDecisions(ctx context.Context, infoHash string) ([]Decision, error) {
	return r.queryDecisions(ctx, `WHERE infohash = ? ORDER BY run_id DESC`, infoHash)
}

// ListSeriesDecisions returns the decisions about one series, newest run first, at most
// limit of them (all when limit <= 0).
func (r *repo) ListSeriesDecisions(ctx context.Context, seriesID int64, limit int) ([]Decision, error) {
	if limit <= 0 {
		return r.queryDecisions(ctx, `WHERE series_id = ? ORDER BY run_id DESC, infohash`, seriesID)
	}
	return r.queryDecisions(ctx, `WHERE series_id = ? ORDER BY run_id DESC, infohash LIMIT ?`, seriesID, limit)
}

// ListEpisodeDecisions returns the decisions about one series whose release covers episode
// (by the episode range recognition found for it), newest run first.
func (r *repo) ListEpisodeDecisions(ctx context.Context, seriesID int64, episode int) ([]Decision, error) {
	return r.queryDecisions(ctx, `JOIN releases rel ON rel.infohash = d.infohash
		WHERE d.series_id = ? AND rel.ep_from <= ? AND rel.ep_to >= ?
		ORDER BY d.run_id DESC, d.infohash`, seriesID, episode, episode)
}

// DecisionQuery narrows SearchDecisions; a zero field does not narrow.
type DecisionQuery struct {
	SeriesID int64
	RunID    int64
	Episode  int    // releases whose recognised episode range covers it
	Title    string // a part of the release title, any case
}

// SearchDecisions returns the decisions q matches, newest run first, limit of them from
// offset on.
func (r *repo) SearchDecisions(ctx context.Context, q DecisionQuery, limit, offset int) ([]Decision, error) {
	var (
		conds []string
		args  []any
	)
	if q.SeriesID != 0 {
		conds, args = append(conds, "d.series_id = ?"), append(args, q.SeriesID)
	}
	if q.RunID != 0 {
		conds, args = append(conds, "d.run_id = ?"), append(args, q.RunID)
	}
	if q.Episode > 0 {
		conds, args = append(conds, "rel.ep_from <= ? AND rel.ep_to >= ?"), append(args, q.Episode, q.Episode)
	}
	if t := strings.TrimSpace(q.Title); t != "" {
		// instr, not LIKE: a % or _ in the text is a literal.
		conds, args = append(conds, "instr(lower(rel.title), lower(?)) > 0"), append(args, t)
	}
	where := "LEFT JOIN releases rel ON rel.infohash = d.infohash"
	if len(conds) > 0 {
		where += " WHERE " + strings.Join(conds, " AND ")
	}
	return r.queryDecisions(ctx, where+" ORDER BY d.run_id DESC, d.infohash LIMIT ? OFFSET ?",
		append(args, limit, max(offset, 0))...)
}

// pruneBatch is how many decisions one statement of PruneDecisions deletes: each statement
// is its own transaction, so writers wait at most one batch.
const pruneBatch = 5000

// PruneDecisions deletes the decisions of the runs that started before before, except those
// of each series' latest run (the blocking cause, api.Causes.Of, reads them), and returns how
// many it deleted. It deletes in batches of pruneBatch.
func (r *repo) PruneDecisions(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		res, err := r.w.ExecContext(ctx, `DELETE FROM decisions WHERE rowid IN (
			SELECT d.rowid FROM runs JOIN decisions d ON d.run_id = runs.id
			WHERE runs.started_at < ? AND (d.series_id IS NULL
				OR d.run_id < (SELECT MAX(x.run_id) FROM decisions x WHERE x.series_id = d.series_id))
			LIMIT ?)`, before.Unix(), pruneBatch)
		if err != nil {
			return total, fmt.Errorf("store: prune decisions: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("store: prune decisions: %w", err)
		}
		total += n
		if n < pruneBatch {
			return total, nil
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
}

// queryDecisions lists decisions (alias d) by the rest of the query, where.
func (r *repo) queryDecisions(ctx context.Context, where string, args ...any) ([]Decision, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT d.run_id, d.infohash, d.series_id, d.verdict, d.reasons_json
		FROM decisions d `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list decisions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Decision
	for rows.Next() {
		var (
			d       Decision
			series  sql.NullInt64
			reasons string
		)
		if err := rows.Scan(&d.RunID, &d.InfoHash, &series, &d.Verdict, &reasons); err != nil {
			return nil, fmt.Errorf("store: list decisions: %w", err)
		}
		d.SeriesID = nullInt64(series)
		if err := json.Unmarshal([]byte(reasons), &d.Reasons); err != nil {
			return nil, fmt.Errorf("store: decision %q reasons: %w", d.InfoHash, err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
