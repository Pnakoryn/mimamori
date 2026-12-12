// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// UpgradeState is where an upgrade stands (upgrades.state).
type UpgradeState string

// Upgrade states.
const (
	UpgradeDownloading UpgradeState = "downloading" // the better release is on its way
	UpgradeReplaced    UpgradeState = "replaced"    // the old file went to the recycle folder
	UpgradeFailed      UpgradeState = "failed"      // the old file stays
	UpgradeRejected    UpgradeState = "rejected"    // rejected in the approval queue
	UpgradeCancelled   UpgradeState = "cancelled"   // the episode was skipped or blocked; the old file stays
)

// UpgradeSpec is what a pick that upgrades a file carries: the episode, the file it
// replaces and why (docs/DESIGN.md §4.2.13). JSON in approvals.upgrade.
type UpgradeSpec struct {
	Episode    int    `json:"episode"`
	OldFileID  int64  `json:"old_file_id"`
	OldPath    string `json:"old_path"`
	OldQuality string `json:"old_quality"`
	NewQuality string `json:"new_quality"`
	Reason     string `json:"reason"`
}

// Upgrade is one row of the upgrade history.
type Upgrade struct {
	ID         int64
	SeriesID   int64
	InfoHash   string
	Title      string
	DownloadID *int64
	UpgradeSpec
	State      UpgradeState
	Note       string
	CreatedAt  time.Time
	FinishedAt *time.Time
}

const upgradeCols = `id, series_id, episode, infohash, title, download_id, old_file_id, old_path, old_quality,
	new_quality, reason, state, note, created_at, finished_at`

// InsertUpgrade records an upgrade and returns its ID. CreatedAt defaults to now.
func (r *repo) InsertUpgrade(ctx context.Context, u Upgrade) (int64, error) {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now()
	}
	var fin any
	if u.FinishedAt != nil {
		fin = u.FinishedAt.Unix()
	}
	res, err := r.w.ExecContext(ctx, `INSERT INTO upgrades (series_id, episode, infohash, title, download_id,
		old_file_id, old_path, old_quality, new_quality, reason, state, note, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.SeriesID, u.Episode, strings.ToLower(u.InfoHash), u.Title, u.DownloadID, u.OldFileID, u.OldPath,
		u.OldQuality, u.NewQuality, u.Reason, string(u.State), u.Note, u.CreatedAt.Unix(), fin)
	if err != nil {
		return 0, fmt.Errorf("store: insert upgrade: %w", err)
	}
	return res.LastInsertId()
}

// FinishUpgrade moves an upgrade that is downloading to state (replaced, failed or cancelled) with a
// note. It reports false when the upgrade is not downloading any more.
func (r *repo) FinishUpgrade(ctx context.Context, id int64, state UpgradeState, note string, now time.Time) (bool, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE upgrades SET state = ?, note = ?, finished_at = ?
		WHERE id = ? AND state = 'downloading'`, string(state), note, now.Unix(), id)
	if err != nil {
		return false, fmt.Errorf("store: finish upgrade %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListUpgrades returns the upgrades of the given series (all when none are given), oldest
// first.
func (r *repo) ListUpgrades(ctx context.Context, seriesIDs ...int64) ([]Upgrade, error) {
	q := `SELECT ` + upgradeCols + ` FROM upgrades`
	args := make([]any, len(seriesIDs))
	if len(seriesIDs) > 0 {
		q += ` WHERE series_id IN (?` + strings.Repeat(", ?", len(seriesIDs)-1) + `)`
		for i, id := range seriesIDs {
			args[i] = id
		}
	}
	rows, err := r.r.QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list upgrades: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Upgrade
	for rows.Next() {
		var (
			u       Upgrade
			dl, old sql.NullInt64
			state   string
			created int64
			fin     sql.NullInt64
		)
		if err := rows.Scan(&u.ID, &u.SeriesID, &u.Episode, &u.InfoHash, &u.Title, &dl, &old, &u.OldPath,
			&u.OldQuality, &u.NewQuality, &u.Reason, &state, &u.Note, &created, &fin); err != nil {
			return nil, fmt.Errorf("store: scan upgrade: %w", err)
		}
		u.DownloadID, u.OldFileID, u.State = nullInt64(dl), old.Int64, UpgradeState(state)
		u.CreatedAt = time.Unix(created, 0).UTC()
		if fin.Valid {
			t := time.Unix(fin.Int64, 0).UTC()
			u.FinishedAt = &t
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// EpisodeKeep is an episode whose file the user keeps as it is (never upgraded).
type EpisodeKeep struct {
	SeriesID  int64
	Episode   int
	Reason    string
	CreatedAt time.Time
}

// SetEpisodeKeep marks (keep) or unmarks episodes of a series as kept.
func (r *repo) SetEpisodeKeep(ctx context.Context, seriesID int64, episodes []int, keep bool, reason string, now time.Time) error {
	for _, ep := range episodes {
		var err error
		if keep {
			_, err = r.w.ExecContext(ctx, `INSERT INTO episode_keep (series_id, episode, reason, created_at)
				VALUES (?, ?, ?, ?) ON CONFLICT(series_id, episode) DO UPDATE SET reason = excluded.reason`,
				seriesID, ep, reason, now.Unix())
		} else {
			_, err = r.w.ExecContext(ctx, `DELETE FROM episode_keep WHERE series_id = ? AND episode = ?`, seriesID, ep)
		}
		if err != nil {
			return fmt.Errorf("store: keep episode %d/%d: %w", seriesID, ep, err)
		}
	}
	return nil
}

// ListEpisodeKeeps returns the kept episodes by series and episode.
func (r *repo) ListEpisodeKeeps(ctx context.Context) (map[int64]map[int]EpisodeKeep, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, episode, reason, created_at FROM episode_keep`)
	if err != nil {
		return nil, fmt.Errorf("store: list kept episodes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]map[int]EpisodeKeep{}
	for rows.Next() {
		var (
			k       EpisodeKeep
			created int64
		)
		if err := rows.Scan(&k.SeriesID, &k.Episode, &k.Reason, &created); err != nil {
			return nil, fmt.Errorf("store: scan kept episode: %w", err)
		}
		k.CreatedAt = time.Unix(created, 0).UTC()
		if out[k.SeriesID] == nil {
			out[k.SeriesID] = map[int]EpisodeKeep{}
		}
		out[k.SeriesID][k.Episode] = k
	}
	return out, rows.Err()
}

// DownloadID returns the id of the download of an info hash, or ErrNotFound.
func (r *repo) DownloadID(ctx context.Context, infoHash string) (int64, error) {
	var id int64
	err := r.r.QueryRowContext(ctx, `SELECT id FROM downloads WHERE infohash = ?`, strings.ToLower(infoHash)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("store: download %q: %w", infoHash, err)
	}
	return id, nil
}
