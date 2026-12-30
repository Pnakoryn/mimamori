// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// EpisodeState is the state of one episode in the ledger (episode_state). The
// state machine and its rules live in internal/ledger; the store only keeps the rows.
type EpisodeState string

// Episode states (the CHECK constraint on episode_state.state).
const (
	EpisodeWanted          EpisodeState = "wanted"
	EpisodeDownloading     EpisodeState = "downloading"
	EpisodeOnDisk          EpisodeState = "on_disk"
	EpisodeUpgrading       EpisodeState = "upgrading" // v15: on disk, a better release is on its way
	EpisodeAcquiredRemoved EpisodeState = "acquired_removed"
	EpisodeWatched         EpisodeState = "watched"
	EpisodeSkipped         EpisodeState = "skipped"
	EpisodeBlocked         EpisodeState = "blocked"
	EpisodeUnavailable     EpisodeState = "unavailable"
)

// EpisodeRecord is the current ledger row of an episode.
type EpisodeRecord struct {
	SeriesID    int64
	Episode     int
	State       EpisodeState
	DownloadID  *int64
	LocalFileID *int64 // nil once the file row is gone
	LocalPath   string // the linked file's path, kept after the file is gone
	Actor       string
	Reason      string
	UpdatedAt   time.Time
}

// EpisodeTransition moves one episode from From to To. From "" means the episode has no row.
// From == To without an Actor only updates the links (no history); with an Actor it re-marks
// the row (actor, reason, time) and records history, e.g. a plain missing episode a person
// then requests. The links replace the row's links.
type EpisodeTransition struct {
	SeriesID    int64
	Episode     int
	From, To    EpisodeState
	Actor       string
	Reason      string
	DownloadID  *int64
	LocalFileID *int64
	LocalPath   string
	At          time.Time
}

// EpisodeEvent is one row of episode_history.
type EpisodeEvent struct {
	ID          int64
	SeriesID    int64
	Episode     int
	From, To    EpisodeState
	Actor       string
	Reason      string
	DownloadID  *int64
	LocalFileID *int64
	At          time.Time
}

// ErrStaleTransition is returned (wrapped) by ApplyEpisodeTransitions when an episode is no
// longer in the state a transition starts from (it changed in the meantime).
var ErrStaleTransition = errors.New("store: episode state changed")

// WholeEpisodes returns the whole episodes a present file counts for in the inventory:
// none unless it is present with a series and known episodes; ".5" episodes are left out.
func (f LocalFile) WholeEpisodes() []int {
	if f.Status != FilePresent || f.SeriesID == nil || f.EpFrom == nil || f.EpTo == nil || *f.EpTo-*f.EpFrom > 5000 {
		return nil
	}
	var out []int
	for ep := math.Ceil(*f.EpFrom); ep <= *f.EpTo; ep++ {
		if ep >= 0 {
			out = append(out, int(ep))
		}
	}
	return out
}

const episodeStateCols = `series_id, episode, state, download_id, local_file_id, local_path, actor, reason, updated_at`

// ListEpisodeStates returns the ledger rows of the given series (all series when none are
// given), ordered by series and episode.
func (r *repo) ListEpisodeStates(ctx context.Context, seriesIDs ...int64) ([]EpisodeRecord, error) {
	q := `SELECT ` + episodeStateCols + ` FROM episode_state`
	args := make([]any, len(seriesIDs))
	if len(seriesIDs) > 0 {
		q += ` WHERE series_id IN (?` + strings.Repeat(", ?", len(seriesIDs)-1) + `)`
		for i, id := range seriesIDs {
			args[i] = id
		}
	}
	rows, err := r.r.QueryContext(ctx, q+` ORDER BY series_id, episode`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list episode states: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []EpisodeRecord
	for rows.Next() {
		var (
			e        EpisodeRecord
			state    string
			dl, file sql.NullInt64
			updated  int64
		)
		if err := rows.Scan(&e.SeriesID, &e.Episode, &state, &dl, &file, &e.LocalPath, &e.Actor, &e.Reason,
			&updated); err != nil {
			return nil, fmt.Errorf("store: list episode states: %w", err)
		}
		e.State, e.DownloadID, e.LocalFileID = EpisodeState(state), nullInt64(dl), nullInt64(file)
		e.UpdatedAt = time.Unix(updated, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ApplyEpisodeTransitions applies ts in order and records each in episode_history. A
// transition whose From does not match the episode's current state fails with
// ErrStaleTransition and nothing is applied. Call it on a Store (it runs in a transaction
// then) or inside WithTx.
func (r *repo) ApplyEpisodeTransitions(ctx context.Context, ts []EpisodeTransition) error {
	for _, t := range ts {
		if err := r.applyEpisodeTransition(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// ApplyEpisodeTransitions applies ts atomically; see repo.ApplyEpisodeTransitions.
func (s *Store) ApplyEpisodeTransitions(ctx context.Context, ts []EpisodeTransition) error {
	if len(ts) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *Tx) error { return tx.ApplyEpisodeTransitions(ctx, ts) })
}

func (r *repo) applyEpisodeTransition(ctx context.Context, t EpisodeTransition) error {
	if t.At.IsZero() {
		t.At = time.Now()
	}
	at := t.At.Unix()
	var cur string
	err := r.w.QueryRowContext(ctx, `SELECT state FROM episode_state WHERE series_id = ? AND episode = ?`,
		t.SeriesID, t.Episode).Scan(&cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		cur = ""
	case err != nil:
		return fmt.Errorf("store: episode %d/%d: %w", t.SeriesID, t.Episode, err)
	}
	if cur != string(t.From) {
		return fmt.Errorf("%w: series %d episode %d is %q, not %q", ErrStaleTransition, t.SeriesID, t.Episode, cur, t.From)
	}
	if t.From == t.To && t.Actor == "" {
		_, err := r.w.ExecContext(ctx, `UPDATE episode_state SET download_id = ?, local_file_id = ?, local_path = ?
			WHERE series_id = ? AND episode = ?`, t.DownloadID, t.LocalFileID, t.LocalPath, t.SeriesID, t.Episode)
		if err != nil {
			return fmt.Errorf("store: relink episode %d/%d: %w", t.SeriesID, t.Episode, err)
		}
		return nil
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO episode_state (`+episodeStateCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(series_id, episode) DO UPDATE SET state = excluded.state, download_id = excluded.download_id,
			local_file_id = excluded.local_file_id, local_path = excluded.local_path, actor = excluded.actor,
			reason = excluded.reason, updated_at = excluded.updated_at`,
		t.SeriesID, t.Episode, string(t.To), t.DownloadID, t.LocalFileID, t.LocalPath, t.Actor, t.Reason, at); err != nil {
		return fmt.Errorf("store: episode %d/%d -> %s: %w", t.SeriesID, t.Episode, t.To, err)
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO episode_history
		(series_id, episode, from_state, to_state, actor, reason, download_id, local_file_id, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.SeriesID, t.Episode, string(t.From), string(t.To), t.Actor, t.Reason, t.DownloadID, t.LocalFileID, at); err != nil {
		return fmt.Errorf("store: episode history %d/%d: %w", t.SeriesID, t.Episode, err)
	}
	return nil
}

// ListEpisodeHistory returns the transitions of a series, oldest first; episode 0 means
// every episode. limit <= 0 returns all, otherwise the newest limit (still oldest first).
func (r *repo) ListEpisodeHistory(ctx context.Context, seriesID int64, episode, limit int) ([]EpisodeEvent, error) {
	q := `SELECT id, series_id, episode, from_state, to_state, actor, reason, download_id, local_file_id, at
		FROM episode_history WHERE series_id = ?`
	args := []any{seriesID}
	if episode != 0 {
		q += ` AND episode = ?`
		args = append(args, episode)
	}
	q += ` ORDER BY id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: episode history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []EpisodeEvent
	for rows.Next() {
		var (
			e        EpisodeEvent
			from, to string
			dl, file sql.NullInt64
			at       int64
		)
		if err := rows.Scan(&e.ID, &e.SeriesID, &e.Episode, &from, &to, &e.Actor, &e.Reason, &dl, &file, &at); err != nil {
			return nil, fmt.Errorf("store: episode history: %w", err)
		}
		e.From, e.To, e.DownloadID, e.LocalFileID = EpisodeState(from), EpisodeState(to), nullInt64(dl), nullInt64(file)
		e.At = time.Unix(at, 0).UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, k := 0, len(out)-1; i < k; i, k = i+1, k-1 {
		out[i], out[k] = out[k], out[i]
	}
	return out, nil
}

// DownloadTitles returns the release title of every download whose release is known, by
// download id.
func (r *repo) DownloadTitles(ctx context.Context) (map[int64]string, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT d.id, r.title FROM downloads d JOIN releases r ON r.infohash = d.infohash`)
	if err != nil {
		return nil, fmt.Errorf("store: download titles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, fmt.Errorf("store: download titles: %w", err)
		}
		out[id] = title
	}
	return out, rows.Err()
}

// RedownloadDownload resets the row of a download that is added to the client again (its
// episodes were re-requested): state queued, added now, no finish time, stall timer, error or progress.
func (r *repo) RedownloadDownload(ctx context.Context, d Download) error {
	if d.AddedAt.IsZero() {
		d.AddedAt = time.Now()
	}
	eps, err := plannedEpisodes(d.Episodes) // the episodes asked for this time
	if err != nil {
		return err
	}
	return r.mustAffect(ctx, `UPDATE downloads SET series_id = ?, ep_from = ?, ep_to = ?, episodes = ?, partial = ?, client_id = ?,
		save_path = ?, state = ?, added_at = ?, finished_at = NULL, stalled_since = NULL, error = '', progress = 0
		WHERE infohash = ?`,
		d.SeriesID, d.EpFrom, d.EpTo, eps, d.Partial, d.ClientID, d.SavePath, string(d.State), d.AddedAt.Unix(), d.InfoHash)
}
