// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FileStatus says whether a local file counts towards a series' inventory.
type FileStatus string

// File statuses.
const (
	// FilePresent: the series and episodes are known; the file counts.
	FilePresent FileStatus = "present"
	// FileUnknown: the scanner could not place the file confidently. It is reported and
	// never counted.
	FileUnknown FileStatus = "unknown"
	// FileIgnored: not an episode (extras, creditless OP/ED, previews).
	FileIgnored FileStatus = "ignored"
)

// LocalFile is one video file in the library.
type LocalFile struct {
	ID int64
	// Path is relative to library_root, slash-separated.
	Path     string
	SeriesID *int64
	Size     int64
	MTime    time.Time
	// EpFrom and EpTo are in the series' own numbering; nil when unknown. ".5" episodes
	// keep their fraction.
	EpFrom, EpTo *float64
	Group        string
	Resolution   string
	Version      int
	ParsedJSON   string
	Status       FileStatus
	Confidence   float64
	Method       string
	Reason       string
	// FolderSeriesID is the folder hint the file was identified with, if any.
	FolderSeriesID *int64
	// Suggestion is the best guess for an unknown file.
	Suggestion *int64
	ScannedAt  time.Time
	// Context is the folder context the file was identified in beyond FolderSeriesID (the
	// library scanner's own encoding); a cached placement is reused only while it matches.
	Context string
}

const localFileCols = `id, path, series_id, size, mtime, ep_from, ep_to, group_name, resolution, version,
	parsed_json, status, confidence, method, reason, folder_series_id, suggestion, scanned_at, ident_context`

func scanLocalFile(row interface{ Scan(...any) error }) (LocalFile, error) {
	var (
		f                  LocalFile
		series, hint, sugg sql.NullInt64
		from, to           sql.NullFloat64
		mtime, scanned     int64
		status             string
	)
	if err := row.Scan(&f.ID, &f.Path, &series, &f.Size, &mtime, &from, &to, &f.Group, &f.Resolution,
		&f.Version, &f.ParsedJSON, &status, &f.Confidence, &f.Method, &f.Reason, &hint, &sugg, &scanned, &f.Context); err != nil {
		return LocalFile{}, err
	}
	f.SeriesID, f.FolderSeriesID, f.Suggestion = nullInt64(series), nullInt64(hint), nullInt64(sugg)
	if from.Valid {
		f.EpFrom = &from.Float64
	}
	if to.Valid {
		f.EpTo = &to.Float64
	}
	f.Status = FileStatus(status)
	f.MTime, f.ScannedAt = time.Unix(mtime, 0).UTC(), time.Unix(scanned, 0).UTC()
	return f, nil
}

// UpsertLocalFile inserts f or replaces the row with the same path. ID is ignored.
func (r *repo) UpsertLocalFile(ctx context.Context, f LocalFile) error {
	if f.Version == 0 {
		f.Version = 1
	}
	if f.ParsedJSON == "" {
		f.ParsedJSON = "{}"
	}
	if f.Status == "" {
		f.Status = FileUnknown
	}
	_, err := r.w.ExecContext(ctx, `INSERT INTO local_files (path, series_id, size, mtime, ep_from, ep_to,
			group_name, resolution, version, parsed_json, status, confidence, method, reason,
			folder_series_id, suggestion, scanned_at, ident_context)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			series_id = excluded.series_id, size = excluded.size, mtime = excluded.mtime,
			ep_from = excluded.ep_from, ep_to = excluded.ep_to, group_name = excluded.group_name,
			resolution = excluded.resolution, version = excluded.version,
			parsed_json = excluded.parsed_json, status = excluded.status,
			confidence = excluded.confidence, method = excluded.method, reason = excluded.reason,
			folder_series_id = excluded.folder_series_id, suggestion = excluded.suggestion,
			scanned_at = excluded.scanned_at, ident_context = excluded.ident_context`,
		f.Path, f.SeriesID, f.Size, f.MTime.Unix(), f.EpFrom, f.EpTo, f.Group, f.Resolution, f.Version,
		f.ParsedJSON, string(f.Status), f.Confidence, f.Method, f.Reason, f.FolderSeriesID, f.Suggestion,
		f.ScannedAt.Unix(), f.Context)
	if err != nil {
		return fmt.Errorf("store: upsert local file %q: %w", f.Path, err)
	}
	return nil
}

// DeleteLocalFile removes the row for path, if any.
func (r *repo) DeleteLocalFile(ctx context.Context, path string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM local_files WHERE path = ?`, path); err != nil {
		return fmt.Errorf("store: delete local file %q: %w", path, err)
	}
	return nil
}

// ListLocalFiles returns every local file, ordered by path.
func (r *repo) ListLocalFiles(ctx context.Context) ([]LocalFile, error) {
	return r.queryLocalFiles(ctx, ``)
}

// ListLocalFilesBySeries returns the files placed in a series, ordered by path.
func (r *repo) ListLocalFilesBySeries(ctx context.Context, seriesID int64) ([]LocalFile, error) {
	return r.queryLocalFiles(ctx, `WHERE series_id = ?`, seriesID)
}

func (r *repo) queryLocalFiles(ctx context.Context, where string, args ...any) ([]LocalFile, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT `+localFileCols+` FROM local_files `+where+` ORDER BY path`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list local files: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LocalFile
	for rows.Next() {
		f, err := scanLocalFile(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list local files: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FolderMethod says how a library folder got its series.
type FolderMethod string

// Folder methods.
const (
	// FolderManual: the user locked the folder to a series (series.folder_locked).
	FolderManual FolderMethod = "manual"
	// FolderAuto: the folder name was identified by the recognition engine.
	FolderAuto FolderMethod = "auto"
	// FolderCreated: mimamori created the folder for the series.
	FolderCreated FolderMethod = "created"
	// FolderNone: unmapped.
	FolderNone FolderMethod = "none"
)

// LibraryFolder is a folder that establishes which series the files inside belong to.
type LibraryFolder struct {
	// Path is relative to library_root, slash-separated.
	Path       string
	SeriesID   *int64
	Confidence float64
	Method     FolderMethod
	// Suggestion is the best guess for an unmapped folder.
	Suggestion *int64
	// Candidates are the series an unmapped folder's name fits equally well, when its
	// contents could not tell them apart either.
	Candidates []int64
	Notes      string
	ScannedAt  time.Time
}

// UpsertLibraryFolder inserts or replaces the row for f.Path.
func (r *repo) UpsertLibraryFolder(ctx context.Context, f LibraryFolder) error {
	_, err := r.w.ExecContext(ctx, `INSERT INTO library_folders
			(path, series_id, confidence, method, suggestion, candidates, notes, scanned_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			series_id = excluded.series_id, confidence = excluded.confidence, method = excluded.method,
			suggestion = excluded.suggestion, candidates = excluded.candidates, notes = excluded.notes,
			scanned_at = excluded.scanned_at`,
		f.Path, f.SeriesID, f.Confidence, string(f.Method), f.Suggestion, joinIDs(f.Candidates), f.Notes,
		f.ScannedAt.Unix())
	if err != nil {
		return fmt.Errorf("store: upsert library folder %q: %w", f.Path, err)
	}
	return nil
}

// DeleteLibraryFolder removes the row for path, if any.
func (r *repo) DeleteLibraryFolder(ctx context.Context, path string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM library_folders WHERE path = ?`, path); err != nil {
		return fmt.Errorf("store: delete library folder %q: %w", path, err)
	}
	return nil
}

// ListLibraryFolders returns every library folder, ordered by path.
func (r *repo) ListLibraryFolders(ctx context.Context) ([]LibraryFolder, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT path, series_id, confidence, method, suggestion, candidates,
		notes, scanned_at FROM library_folders ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("store: list library folders: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []LibraryFolder
	for rows.Next() {
		var (
			f             LibraryFolder
			series, sugg  sql.NullInt64
			method, cands string
			scanned       int64
		)
		if err := rows.Scan(&f.Path, &series, &f.Confidence, &method, &sugg, &cands, &f.Notes, &scanned); err != nil {
			return nil, fmt.Errorf("store: list library folders: %w", err)
		}
		if f.Candidates, err = splitIDs(cands); err != nil {
			return nil, fmt.Errorf("store: library folder %q: %w", f.Path, err)
		}
		f.SeriesID, f.Suggestion = nullInt64(series), nullInt64(sugg)
		f.Method, f.ScannedAt = FolderMethod(method), time.Unix(scanned, 0).UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}

// joinIDs stores IDs as "1,2,3".
func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func splitIDs(s string) ([]int64, error) {
	if s == "" {
		return nil, nil
	}
	var out []int64
	for _, p := range strings.Split(s, ",") {
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("bad candidate list %q", s)
		}
		out = append(out, id)
	}
	return out, nil
}

// AddTitleIfMissing inserts a title unless the series already has one with the same text;
// an existing title keeps its kind (a folder name never demotes a main title).
func (r *repo) AddTitleIfMissing(ctx context.Context, t SeriesTitle) (bool, error) {
	res, err := r.w.ExecContext(ctx, `INSERT INTO series_titles (series_id, title, kind, normalized, provider)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(series_id, title) DO NOTHING`,
		t.SeriesID, t.Title, string(t.Kind), t.Normalized, t.Provider)
	if err != nil {
		return false, fmt.Errorf("store: add title: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
