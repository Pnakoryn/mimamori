// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// DownloadState is the lifecycle state of a download we handed to the client.
type DownloadState string

// Download states (the CHECK constraint on downloads.state).
const (
	DownloadQueued      DownloadState = "queued"
	DownloadDownloading DownloadState = "downloading"
	DownloadCompleted   DownloadState = "completed"
	DownloadFailed      DownloadState = "failed"
	DownloadStalled     DownloadState = "stalled"
	DownloadRemoved     DownloadState = "removed"
)

// VanishedError is the error of a download that is gone from the client without us removing
// it (vanished): its row is removed with this text, so the Downloads page can tell it apart
// and the ledger knows it may have finished.
const VanishedError = "no longer in the client"

// Download is one torrent we added (the archive: a row stays after it is gone from the client).
type Download struct {
	ID           int64
	InfoHash     string
	SeriesID     *int64
	EpFrom, EpTo *int
	// Episodes are the episodes the download was planned for when they are fewer than
	// EpFrom-EpTo (a grab of 4-5 from a 1-28 batch); nil: the whole range. An upsert
	// without them keeps the stored ones.
	Episodes []int
	// Partial: the client downloads only Episodes (a file selection), so the other episodes of
	// EpFrom-EpTo are not coming with it.
	Partial    bool
	ClientID   string
	SavePath   string
	State      DownloadState
	AddedAt    time.Time
	FinishedAt *time.Time
	// StalledSince is when the torrent was first seen making no progress, nil while it progresses.
	StalledSince *time.Time
	Error        string
	// Progress is the last progress the tracker saw, 0..1; 1 once completed.
	Progress float64
}

// HeldEpisodes are the episodes the torrent brings: Episodes of a partial download, else the
// whole range. nil when they are unknown (or the range is a misparse).
func (d Download) HeldEpisodes() []int {
	if d.Partial {
		return d.Episodes
	}
	if d.EpFrom == nil || d.EpTo == nil || *d.EpTo-*d.EpFrom > 5000 {
		return nil
	}
	var out []int
	for ep := max(*d.EpFrom, 0); ep <= *d.EpTo; ep++ {
		out = append(out, ep)
	}
	return out
}

// FileSelection says which files of a torrent to download. Paths are those of the .torrent
// file ("/"-separated, with the torrent's own folder).
type FileSelection struct {
	Keep []string `json:"keep"`
	Skip []string `json:"skip"`
	// Size is the size of the kept files in bytes.
	Size int64 `json:"size"`
}

// plannedEpisodes is the downloads.episodes value of eps: a JSON array, NULL for nil.
func plannedEpisodes(eps []int) (any, error) {
	if eps == nil {
		return nil, nil
	}
	b, err := json.Marshal(eps)
	return string(b), err
}

// UpsertDownload inserts d or, if its info hash is known, updates everything but the
// id and added_at. AddedAt defaults to now.
func (r *repo) UpsertDownload(ctx context.Context, d Download) error {
	if d.AddedAt.IsZero() {
		d.AddedAt = time.Now()
	}
	var fin, stalled any
	if d.FinishedAt != nil {
		fin = d.FinishedAt.Unix()
	}
	if d.StalledSince != nil {
		stalled = d.StalledSince.Unix()
	}
	eps, err := plannedEpisodes(d.Episodes)
	if err != nil {
		return err
	}
	_, err = r.w.ExecContext(ctx, `INSERT INTO downloads
		(infohash, series_id, ep_from, ep_to, episodes, client_id, save_path, state, added_at, finished_at, error, stalled_since, progress, partial)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(infohash) DO UPDATE SET
			series_id = excluded.series_id, ep_from = excluded.ep_from, ep_to = excluded.ep_to,
			episodes = COALESCE(excluded.episodes, downloads.episodes),
			client_id = excluded.client_id, save_path = excluded.save_path, state = excluded.state,
			finished_at = excluded.finished_at, error = excluded.error,
			stalled_since = excluded.stalled_since, progress = excluded.progress, partial = excluded.partial`,
		d.InfoHash, d.SeriesID, d.EpFrom, d.EpTo, eps, d.ClientID, d.SavePath, string(d.State),
		d.AddedAt.Unix(), fin, d.Error, stalled, d.Progress, d.Partial)
	if err != nil {
		return fmt.Errorf("store: upsert download %q: %w", d.InfoHash, err)
	}
	return nil
}

// ListDownloads returns every download, oldest first.
func (r *repo) ListDownloads(ctx context.Context) ([]Download, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT id, infohash, series_id, ep_from, ep_to, episodes, client_id,
		save_path, state, added_at, finished_at, error, stalled_since, progress, partial FROM downloads ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: list downloads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Download
	for rows.Next() {
		var (
			d                              Download
			series, from, to, fin, stalled sql.NullInt64
			state                          string
			added                          int64
			eps                            sql.NullString
		)
		if err := rows.Scan(&d.ID, &d.InfoHash, &series, &from, &to, &eps, &d.ClientID, &d.SavePath,
			&state, &added, &fin, &d.Error, &stalled, &d.Progress, &d.Partial); err != nil {
			return nil, fmt.Errorf("store: list downloads: %w", err)
		}
		if eps.Valid {
			if err := json.Unmarshal([]byte(eps.String), &d.Episodes); err != nil {
				return nil, fmt.Errorf("store: download %q episodes: %w", d.InfoHash, err)
			}
		}
		d.SeriesID, d.EpFrom, d.EpTo = nullInt64(series), nullInt(from), nullInt(to)
		d.State = DownloadState(state)
		d.AddedAt = time.Unix(added, 0).UTC()
		if fin.Valid {
			t := time.Unix(fin.Int64, 0).UTC()
			d.FinishedAt = &t
		}
		if stalled.Valid {
			t := time.Unix(stalled.Int64, 0).UTC()
			d.StalledSince = &t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SetSeriesGates stores the series' gate overrides (a JSON object, gates.Patch).
func (r *repo) SetSeriesGates(ctx context.Context, seriesID int64, patch []byte) error {
	_, err := r.w.ExecContext(ctx, `INSERT INTO series_gates (series_id, gates_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(series_id) DO UPDATE SET gates_json = excluded.gates_json, updated_at = excluded.updated_at`,
		seriesID, string(patch), time.Now().Unix())
	if err != nil {
		return fmt.Errorf("store: set series gates %d: %w", seriesID, err)
	}
	return nil
}

// ClearSeriesGates removes the overrides so the series follows the global gates;
// ErrNotFound if it had none.
func (r *repo) ClearSeriesGates(ctx context.Context, seriesID int64) error {
	return r.mustAffect(ctx, `DELETE FROM series_gates WHERE series_id = ?`, seriesID)
}

// ListSeriesGates returns every series' gate overrides (JSON objects), keyed by series id.
func (r *repo) ListSeriesGates(ctx context.Context) (map[int64][]byte, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, gates_json FROM series_gates`)
	if err != nil {
		return nil, fmt.Errorf("store: list series gates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]byte{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, fmt.Errorf("store: list series gates: %w", err)
		}
		out[id] = []byte(p)
	}
	return out, rows.Err()
}

// EpisodeFirstSeen returns, per episode of the series, the earliest upload time of a
// recognised single-episode release (not a batch, not a remake): roughly when it aired.
func (r *repo) EpisodeFirstSeen(ctx context.Context, seriesID int64) (map[int]time.Time, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT ep_from, MIN(pub_date) FROM releases
		WHERE series_id = ? AND ep_from IS NOT NULL AND ep_from = ep_to AND is_batch = 0 AND remake = 0
			AND pub_date IS NOT NULL
		GROUP BY ep_from`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("store: episode first seen %d: %w", seriesID, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int]time.Time{}
	for rows.Next() {
		var ep int
		var at int64
		if err := rows.Scan(&ep, &at); err != nil {
			return nil, fmt.Errorf("store: episode first seen %d: %w", seriesID, err)
		}
		out[ep] = time.Unix(at, 0).UTC()
	}
	return out, rows.Err()
}

// CountDownloadsSince counts the downloads added at or after t (any state).
func (r *repo) CountDownloadsSince(ctx context.Context, t time.Time) (int, error) {
	var n int
	if err := r.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM downloads WHERE added_at >= ?`, t.Unix()).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count downloads: %w", err)
	}
	return n, nil
}

// MaxReleaseEpisode returns the highest episode any recognised release of the series
// reports (batches count with their last episode); 0 when there is none.
func (r *repo) MaxReleaseEpisode(ctx context.Context, seriesID int64) (int, error) {
	var v sql.NullInt64
	err := r.r.QueryRowContext(ctx,
		`SELECT MAX(ep_to) FROM releases WHERE series_id = ? AND remake = 0`, seriesID).Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: max release episode %d: %w", seriesID, err)
	}
	return int(v.Int64), nil
}
