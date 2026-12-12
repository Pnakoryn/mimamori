// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// EmbeddedTorrent is a torrent of the embedded download client (embedded_torrents, schema
// v17): what the adapter needs to add it to the engine again after a restart.
type EmbeddedTorrent struct {
	Instance string
	InfoHash string
	Name     string
	Magnet   string
	Torrent  []byte // the .torrent file; nil until a magnet's metadata arrived
	SavePath string
	Tags     []string
	Category string
	Stopped  bool
	Seeded   bool // the seeding rules stopped its upload
	// Verify: the torrent was added over files an earlier removal kept and they have not all
	// been hashed again yet; until then the piece completion of the earlier run is not trusted.
	Verify      bool
	Uploaded    int64
	Downloaded  int64
	AddedAt     time.Time
	CompletedAt *time.Time
}

// UpsertEmbeddedTorrent inserts t or replaces the row of its instance and info hash.
func (r *repo) UpsertEmbeddedTorrent(ctx context.Context, t EmbeddedTorrent) error {
	tags, err := json.Marshal(nonNil(t.Tags))
	if err != nil {
		return err
	}
	if t.AddedAt.IsZero() {
		t.AddedAt = time.Now()
	}
	var done any
	if t.CompletedAt != nil {
		done = t.CompletedAt.Unix()
	}
	_, err = r.w.ExecContext(ctx, `INSERT INTO embedded_torrents (instance, infohash, name, magnet, torrent,
		save_path, tags_json, category, stopped, seeded, uploaded, downloaded, added_at, completed_at, verify)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instance, infohash) DO UPDATE SET name = excluded.name, magnet = excluded.magnet,
			torrent = excluded.torrent, save_path = excluded.save_path, tags_json = excluded.tags_json,
			category = excluded.category, stopped = excluded.stopped, seeded = excluded.seeded,
			uploaded = excluded.uploaded, downloaded = excluded.downloaded, completed_at = excluded.completed_at,
			verify = excluded.verify`,
		t.Instance, strings.ToLower(t.InfoHash), t.Name, t.Magnet, t.Torrent, t.SavePath, string(tags), t.Category,
		t.Stopped, t.Seeded, t.Uploaded, t.Downloaded, t.AddedAt.Unix(), done, t.Verify)
	if err != nil {
		return fmt.Errorf("store: upsert embedded torrent %q: %w", t.InfoHash, err)
	}
	return nil
}

// ListEmbeddedTorrents returns the torrents of an instance, oldest first.
func (r *repo) ListEmbeddedTorrents(ctx context.Context, instance string) ([]EmbeddedTorrent, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT infohash, name, magnet, torrent, save_path, tags_json, category,
		stopped, seeded, uploaded, downloaded, added_at, completed_at, verify
		FROM embedded_torrents WHERE instance = ? ORDER BY added_at, infohash`, instance)
	if err != nil {
		return nil, fmt.Errorf("store: list embedded torrents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []EmbeddedTorrent
	for rows.Next() {
		t := EmbeddedTorrent{Instance: instance}
		var (
			tags  string
			added int64
			done  sql.NullInt64
		)
		if err := rows.Scan(&t.InfoHash, &t.Name, &t.Magnet, &t.Torrent, &t.SavePath, &tags, &t.Category,
			&t.Stopped, &t.Seeded, &t.Uploaded, &t.Downloaded, &added, &done, &t.Verify); err != nil {
			return nil, fmt.Errorf("store: list embedded torrents: %w", err)
		}
		if err := json.Unmarshal([]byte(tags), &t.Tags); err != nil {
			return nil, fmt.Errorf("store: embedded torrent %s: tags: %w", t.InfoHash, err)
		}
		t.AddedAt = time.Unix(added, 0).UTC()
		if done.Valid {
			d := time.Unix(done.Int64, 0).UTC()
			t.CompletedAt = &d
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteEmbeddedTorrent removes a torrent of an instance; a missing row is not an error.
func (r *repo) DeleteEmbeddedTorrent(ctx context.Context, instance, infoHash string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM embedded_torrents WHERE instance = ? AND infohash = ?`,
		instance, strings.ToLower(infoHash)); err != nil {
		return fmt.Errorf("store: delete embedded torrent %q: %w", infoHash, err)
	}
	return nil
}

// EmbeddedKeptFile is a file the embedded client created for an info hash and left on disk when
// the torrent was removed (embedded_kept), as it was at that moment.
type EmbeddedKeptFile struct {
	Instance string
	InfoHash string
	Path     string
	Size     int64
	ModTime  int64 // unix nanoseconds
}

// KeepEmbeddedFile records a kept file. Its path has one record: an older one, of whatever info
// hash, is replaced.
func (r *repo) KeepEmbeddedFile(ctx context.Context, f EmbeddedKeptFile) error {
	if _, err := r.w.ExecContext(ctx, `INSERT OR REPLACE INTO embedded_kept (instance, path, infohash, size, mtime_ns)
		VALUES (?, ?, ?, ?, ?)`, f.Instance, f.Path, strings.ToLower(f.InfoHash), f.Size, f.ModTime); err != nil {
		return fmt.Errorf("store: keep embedded file %q: %w", f.Path, err)
	}
	return nil
}

// EmbeddedKeptFiles returns the kept files of an info hash.
func (r *repo) EmbeddedKeptFiles(ctx context.Context, instance, infoHash string) ([]EmbeddedKeptFile, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT path, size, mtime_ns FROM embedded_kept
		WHERE instance = ? AND infohash = ? ORDER BY path`, instance, strings.ToLower(infoHash))
	if err != nil {
		return nil, fmt.Errorf("store: kept embedded files %q: %w", infoHash, err)
	}
	defer func() { _ = rows.Close() }()
	var out []EmbeddedKeptFile
	for rows.Next() {
		f := EmbeddedKeptFile{Instance: instance, InfoHash: strings.ToLower(infoHash)}
		if err := rows.Scan(&f.Path, &f.Size, &f.ModTime); err != nil {
			return nil, fmt.Errorf("store: kept embedded files %q: %w", infoHash, err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ForgetEmbeddedFiles drops the kept files of an info hash: they are a torrent's again, or
// they were deleted.
func (r *repo) ForgetEmbeddedFiles(ctx context.Context, instance, infoHash string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM embedded_kept WHERE instance = ? AND infohash = ?`,
		instance, strings.ToLower(infoHash)); err != nil {
		return fmt.Errorf("store: forget embedded files %q: %w", infoHash, err)
	}
	return nil
}

// DownloadStateOf returns the state of the download of an info hash and where its files
// are (the series folder once the tracker copied them out of download_dir), or ErrNotFound.
func (r *repo) DownloadStateOf(ctx context.Context, infoHash string) (DownloadState, string, error) {
	var state, savePath string
	err := r.r.QueryRowContext(ctx, `SELECT state, save_path FROM downloads WHERE infohash = ?`,
		strings.ToLower(infoHash)).Scan(&state, &savePath)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("store: download %q: %w", infoHash, err)
	}
	return DownloadState(state), savePath, nil
}
