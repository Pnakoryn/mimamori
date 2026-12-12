// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Series is one entry of the catalog: a season or cour on the user's list(s). ID is the
// internal series ID; the series' IDs at the list and metadata sites are its external IDs
// (ExternalIDs). A new series takes its AniList ID as internal ID when it has one and the
// number is free (NewSeriesID), so for AniList users the two agree. Code must not rely on that.
type Series struct {
	ID           int64
	TitleRomaji  string
	TitleEnglish string
	TitleNative  string
	Format       string
	AiringStatus string
	Episodes     *int
	NextAiringEp *int
	NextAiringAt *time.Time
	// LastAiredEp/At: the previous next-airing data, kept when AniList moves on.
	LastAiredEp *int
	LastAiredAt *time.Time
	SeasonYear  *int
	ListStatus  string
	Progress    int
	// User-owned fields: UpsertSeries never overwrites them on an existing row.
	FolderPath   *string
	FolderLocked bool
	Monitored    bool
	// Tracked: the app saw the series monitored at least once, so it was not
	// finished before it entered the catalog. SetSeriesMonitored and MarkMonitoredTracked
	// set it; UpsertSeries never writes it and nothing clears it.
	Tracked   bool
	UpdatedAt time.Time
	// ShowMapping is the Jellyfin show mapping; UpsertSeries never writes it.
	ShowMapping ShowMapping
	// The archive, set with SetSeriesArchived and SetSeriesArchiveNote; UpsertSeries
	// never writes them. ArchivedAt and ArchivePath: when and where the series folder was
	// moved to archive_root (nil: not archived). ArchiveNote: why the last archiving was
	// skipped ("" none).
	ArchivedAt  *time.Time
	ArchivePath *string
	ArchiveNote string
	// CoverURL is the provider's cover image URL ("" none); UpsertSeries writes it and clears
	// CoverFile when it changes. CoverFile is the file name under <data_dir>/covers/ ("" until
	// fetched), set with SetSeriesCoverFile.
	CoverURL  string
	CoverFile string
}

// Show mapping sources.
const (
	ShowSourceNone   = ""
	ShowSourceAuto   = "auto"
	ShowSourceManual = "manual"
)

// ShowMapping says which Jellyfin show and season a series belongs to. Season nil is a
// movie (its own show); 0 is Specials. EpOffset is added to a file's episode number.
type ShowMapping struct {
	Title    string
	Season   *int
	EpOffset int
	Source   string
}

// Title is the series' display title: romaji, else English.
func (s Series) Title() string {
	if s.TitleRomaji != "" {
		return s.TitleRomaji
	}
	return s.TitleEnglish
}

const seriesCols = `id, title_romaji, title_english, title_native, format, airing_status,
	episodes, next_airing_ep, next_airing_at, season_year, list_status, progress,
	folder_path, folder_locked, monitored, updated_at, last_aired_ep, last_aired_at,
	show_title, show_season, show_ep_offset, show_source, archived_at, archive_path, archive_note,
	cover_url, cover_file, tracked`

// seriesInsertCols are the columns UpsertSeries writes: seriesCols without the show mapping
// and the archive.
const seriesInsertCols = `id, title_romaji, title_english, title_native, format, airing_status,
	episodes, next_airing_ep, next_airing_at, season_year, list_status, progress,
	folder_path, folder_locked, monitored, updated_at, last_aired_ep, last_aired_at, cover_url`

func scanSeries(row interface{ Scan(...any) error }) (Series, error) {
	var (
		s                   Series
		airAt, updated      sql.NullInt64
		eps, nextEp, year   sql.NullInt64
		folder              sql.NullString
		locked, monitored   bool
		lastEp, lastAt      sql.NullInt64
		showSeason          sql.NullInt64
		archivedAt          sql.NullInt64
		archivePath         sql.NullString
		coverURL, coverFile sql.NullString
	)
	if err := row.Scan(&s.ID, &s.TitleRomaji, &s.TitleEnglish, &s.TitleNative, &s.Format,
		&s.AiringStatus, &eps, &nextEp, &airAt, &year, &s.ListStatus, &s.Progress,
		&folder, &locked, &monitored, &updated, &lastEp, &lastAt,
		&s.ShowMapping.Title, &showSeason, &s.ShowMapping.EpOffset, &s.ShowMapping.Source,
		&archivedAt, &archivePath, &s.ArchiveNote, &coverURL, &coverFile, &s.Tracked); err != nil {
		return Series{}, err
	}
	s.Episodes = nullInt(eps)
	s.NextAiringEp = nullInt(nextEp)
	s.SeasonYear = nullInt(year)
	s.LastAiredEp = nullInt(lastEp)
	s.ShowMapping.Season = nullInt(showSeason)
	if lastAt.Valid {
		t := time.Unix(lastAt.Int64, 0).UTC()
		s.LastAiredAt = &t
	}
	if airAt.Valid {
		t := time.Unix(airAt.Int64, 0).UTC()
		s.NextAiringAt = &t
	}
	if folder.Valid {
		s.FolderPath = &folder.String
	}
	if archivedAt.Valid {
		t := time.Unix(archivedAt.Int64, 0).UTC()
		s.ArchivedAt = &t
	}
	if archivePath.Valid {
		s.ArchivePath = &archivePath.String
	}
	s.CoverURL, s.CoverFile = coverURL.String, coverFile.String
	s.FolderLocked, s.Monitored = locked, monitored
	s.UpdatedAt = time.Unix(updated.Int64, 0).UTC()
	return s, nil
}

func nullInt64(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

func nullInt(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

// UpsertSeries inserts s, or updates the list- and metadata-derived fields of an existing
// row. FolderPath, FolderLocked and Monitored are only used on insert; change
// them with SetSeriesFolder and SetSeriesMonitored. UpdatedAt is set to now.
func (r *repo) UpsertSeries(ctx context.Context, s Series) error {
	var coverURL any // NULL when none
	if s.CoverURL != "" {
		coverURL = s.CoverURL
	}
	var airAt any
	if s.NextAiringAt != nil {
		airAt = s.NextAiringAt.Unix()
	}
	_, err := r.w.ExecContext(ctx, `INSERT INTO series (`+seriesInsertCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			last_aired_ep = CASE WHEN series.next_airing_ep IS NOT NULL
				AND series.next_airing_ep IS NOT excluded.next_airing_ep
				THEN series.next_airing_ep ELSE series.last_aired_ep END,
			last_aired_at = CASE WHEN series.next_airing_ep IS NOT NULL
				AND series.next_airing_ep IS NOT excluded.next_airing_ep
				THEN series.next_airing_at ELSE series.last_aired_at END,
			cover_file = CASE WHEN series.cover_url IS NOT excluded.cover_url THEN NULL
				ELSE series.cover_file END,
			cover_url = excluded.cover_url,
			title_romaji = excluded.title_romaji,
			title_english = excluded.title_english, title_native = excluded.title_native,
			format = excluded.format, airing_status = excluded.airing_status,
			episodes = excluded.episodes, next_airing_ep = excluded.next_airing_ep,
			next_airing_at = excluded.next_airing_at, season_year = excluded.season_year,
			list_status = excluded.list_status, progress = excluded.progress,
			updated_at = excluded.updated_at`,
		s.ID, s.TitleRomaji, s.TitleEnglish, s.TitleNative, s.Format, s.AiringStatus,
		s.Episodes, s.NextAiringEp, airAt, s.SeasonYear, s.ListStatus, s.Progress,
		s.FolderPath, s.FolderLocked, s.Monitored, time.Now().Unix(), nil, nil, coverURL)
	if err != nil {
		return fmt.Errorf("store: upsert series %d: %w", s.ID, err)
	}
	return nil
}

// GetSeries returns the series with the given internal ID, or ErrNotFound.
func (r *repo) GetSeries(ctx context.Context, id int64) (Series, error) {
	s, err := scanSeries(r.r.QueryRowContext(ctx, `SELECT `+seriesCols+` FROM series WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Series{}, ErrNotFound
	}
	if err != nil {
		return Series{}, fmt.Errorf("store: get series %d: %w", id, err)
	}
	return s, nil
}

// ListSeries returns all series ordered by id.
func (r *repo) ListSeries(ctx context.Context) ([]Series, error) {
	return r.ListSeriesByListStatus(ctx)
}

// SeriesTitles returns the display title (DisplayTitle) of every series by id. It reads only
// the title columns: the pages that name the series of approvals or downloads call it.
func (r *repo) SeriesTitles(ctx context.Context) (map[int64]string, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT id, title_romaji, title_english, title_native FROM series`)
	if err != nil {
		return nil, fmt.Errorf("store: series titles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var romaji, english, native string
		if err := rows.Scan(&id, &romaji, &english, &native); err != nil {
			return nil, fmt.Errorf("store: series titles: %w", err)
		}
		out[id] = DisplayTitle(id, romaji, english, native)
	}
	return out, rows.Err()
}

// ListSeriesByListStatus returns the series whose list status is one of statuses, ordered by
// id; every series when statuses is empty.
func (r *repo) ListSeriesByListStatus(ctx context.Context, statuses ...string) ([]Series, error) {
	query, args := `SELECT `+seriesCols+` FROM series ORDER BY id`, []any{}
	if len(statuses) > 0 {
		for _, s := range statuses {
			args = append(args, s)
		}
		query = `SELECT ` + seriesCols + ` FROM series WHERE list_status IN (` +
			strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `) ORDER BY id`
	}
	rows, err := r.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list series: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Series
	for rows.Next() {
		s, err := scanSeries(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list series: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SeriesCounts are the catalog's series counted by list status, and those of the given formats.
type SeriesCounts struct {
	ByListStatus map[string]int
	OfFormats    int
}

// CountSeries counts the series by list status and those whose format (upper-cased) is one
// of formats, in one query.
func (r *repo) CountSeries(ctx context.Context, formats ...string) (SeriesCounts, error) {
	in, args := "NULL", []any{}
	if len(formats) > 0 {
		in = strings.TrimSuffix(strings.Repeat("?,", len(formats)), ",")
		for _, f := range formats {
			args = append(args, f)
		}
	}
	rows, err := r.r.QueryContext(ctx, `SELECT list_status, COUNT(*),
		COALESCE(SUM(UPPER(format) IN (`+in+`)), 0) FROM series GROUP BY list_status`, args...)
	if err != nil {
		return SeriesCounts{}, fmt.Errorf("store: count series: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := SeriesCounts{ByListStatus: map[string]int{}}
	for rows.Next() {
		var (
			status string
			n, of  int
		)
		if err := rows.Scan(&status, &n, &of); err != nil {
			return SeriesCounts{}, fmt.Errorf("store: count series: %w", err)
		}
		out.ByListStatus[status] += n
		out.OfFormats += of
	}
	return out, rows.Err()
}

// DeleteSeries removes a series; titles, relations and external IDs cascade. Its episode
// file overrides go too (file_overrides has no foreign key), in one transaction.
func (s *Store) DeleteSeries(ctx context.Context, id int64) error {
	return s.WithTx(ctx, func(tx *Tx) error { return tx.DeleteSeries(ctx, id) })
}

// DeleteSeries is the in-transaction form of Store.DeleteSeries.
func (r *repo) DeleteSeries(ctx context.Context, id int64) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM file_overrides WHERE series_id = ?`, id); err != nil {
		return fmt.Errorf("store: delete series file overrides: %w", err)
	}
	return r.mustAffect(ctx, `DELETE FROM series WHERE id = ?`, id)
}

// SetSeriesCoverFile records the fetched cover file name; it only applies while the series
// still has coverURL, so a cover URL changed meanwhile is not marked as fetched.
func (r *repo) SetSeriesCoverFile(ctx context.Context, id int64, coverURL, file string) error {
	return r.mustAffect(ctx, `UPDATE series SET cover_file = ? WHERE id = ? AND cover_url = ?`, file, id, coverURL)
}

// SetSeriesFolder sets the library folder (nil clears it) and its lock flag.
func (r *repo) SetSeriesFolder(ctx context.Context, id int64, path *string, locked bool) error {
	return r.mustAffect(ctx, `UPDATE series SET folder_path = ?, folder_locked = ? WHERE id = ?`, path, locked, id)
}

// SetSeriesMonitored toggles whether the series is searched for new episodes; monitoring
// it also marks it tracked.
func (r *repo) SetSeriesMonitored(ctx context.Context, id int64, monitored bool) error {
	return r.mustAffect(ctx, `UPDATE series SET monitored = ?, tracked = tracked OR ? WHERE id = ?`,
		monitored, monitored, id)
}

// MarkMonitoredTracked marks every monitored series tracked. The orchestrator calls
// it after each list sync: a series the sync added in a status it does not monitor (an old
// COMPLETED show) is inserted monitored and unmonitored in the same transaction, so only
// the committed state tells.
func (r *repo) MarkMonitoredTracked(ctx context.Context) error {
	if _, err := r.w.ExecContext(ctx, `UPDATE series SET tracked = 1 WHERE monitored = 1 AND tracked = 0`); err != nil {
		return fmt.Errorf("store: mark tracked: %w", err)
	}
	return nil
}

// SetShowMapping stores the Jellyfin show mapping of a series (m.Source says who set it).
func (r *repo) SetShowMapping(ctx context.Context, id int64, m ShowMapping) error {
	return r.mustAffect(ctx, `UPDATE series SET show_title = ?, show_season = ?, show_ep_offset = ?,
		show_source = ? WHERE id = ?`, m.Title, m.Season, m.EpOffset, m.Source, id)
}

// SetShowMappingAuto stores a derived show mapping unless the series is mapped by hand;
// it reports whether the row was written.
func (r *repo) SetShowMappingAuto(ctx context.Context, id int64, m ShowMapping) (bool, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE series SET show_title = ?, show_season = ?, show_ep_offset = ?,
		show_source = ? WHERE id = ? AND show_source != ?`, m.Title, m.Season, m.EpOffset, ShowSourceAuto, id, ShowSourceManual)
	if err != nil {
		return false, fmt.Errorf("store: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClearShowMappingAuto drops a derived show mapping (show_source back to ”); a mapping
// set by hand stays. It reports whether the row was written.
func (r *repo) ClearShowMappingAuto(ctx context.Context, id int64) (bool, error) {
	res, err := r.w.ExecContext(ctx, `UPDATE series SET show_title = '', show_season = NULL, show_ep_offset = 0,
		show_source = '' WHERE id = ? AND show_source = ?`, id, ShowSourceAuto)
	if err != nil {
		return false, fmt.Errorf("store: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetSeriesArchived records that the series folder was moved to path at at and
// clears the archive note.
func (r *repo) SetSeriesArchived(ctx context.Context, id int64, path string, at time.Time) error {
	return r.mustAffect(ctx, `UPDATE series SET archived_at = ?, archive_path = ?, archive_note = ''
		WHERE id = ?`, at.Unix(), path, id)
}

// SetSeriesArchiveNote stores why archiving the series was skipped ("" clears it).
func (r *repo) SetSeriesArchiveNote(ctx context.Context, id int64, note string) error {
	return r.mustAffect(ctx, `UPDATE series SET archive_note = ? WHERE id = ?`, note, id)
}

// mustAffect executes q and returns ErrNotFound if no row changed.
func (r *repo) mustAffect(ctx context.Context, q string, args ...any) error {
	res, err := r.w.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetSeriesListState sets the list status and progress of a series: for a list entry
// whose metadata was not available, so the catalog fields stay as they are.
func (r *repo) SetSeriesListState(ctx context.Context, id int64, status string, progress int) error {
	return r.mustAffect(ctx, `UPDATE series SET list_status = ?, progress = ?, updated_at = ? WHERE id = ?`,
		status, progress, time.Now().Unix(), id)
}

// ListEntry is what one list instance says about a series.
type ListEntry struct {
	SeriesID int64
	Instance string
	Status   string
	Progress int
}

// ReplaceListEntries replaces every list entry with the given ones: the list sync fetches
// all lists in full, so the table is exactly what the lists say now.
func (r *repo) ReplaceListEntries(ctx context.Context, entries []ListEntry) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM series_list_entries`); err != nil {
		return fmt.Errorf("store: clear list entries: %w", err)
	}
	for _, e := range entries {
		if err := r.SetListEntry(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// SetListEntry adds or replaces one instance's entry of a series: a write to that list
// (listsync.Follow), which the next sync confirms.
func (r *repo) SetListEntry(ctx context.Context, e ListEntry) error {
	if _, err := r.w.ExecContext(ctx, `INSERT INTO series_list_entries (series_id, instance, status, progress, updated_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (series_id, instance) DO UPDATE SET status = excluded.status,
		progress = excluded.progress, updated_at = excluded.updated_at`,
		e.SeriesID, e.Instance, e.Status, e.Progress, time.Now().Unix()); err != nil {
		return fmt.Errorf("store: list entry of series %d: %w", e.SeriesID, err)
	}
	return nil
}

// DeleteListEntry removes one instance's entry of a series; none is not an error.
func (r *repo) DeleteListEntry(ctx context.Context, seriesID int64, instance string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM series_list_entries WHERE series_id = ? AND instance = ?`,
		seriesID, instance); err != nil {
		return fmt.Errorf("store: delete list entry of series %d: %w", seriesID, err)
	}
	return nil
}

// ListEntriesOf returns what each list instance says about the series, by instance.
func (r *repo) ListEntriesOf(ctx context.Context, seriesID int64) ([]ListEntry, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, instance, status, progress FROM series_list_entries
		WHERE series_id = ? ORDER BY instance`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("store: list entries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ListEntry
	for rows.Next() {
		var e ListEntry
		if err := rows.Scan(&e.SeriesID, &e.Instance, &e.Status, &e.Progress); err != nil {
			return nil, fmt.Errorf("store: list entries: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DisplayTitle is the title a series is shown with: romaji, else English, else native,
// else "Series <id>". api.DisplayTitle and the layout derivation both use it.
func DisplayTitle(id int64, romaji, english, native string) string {
	switch {
	case romaji != "":
		return romaji
	case english != "":
		return english
	case native != "":
		return native
	}
	return "Series " + strconv.FormatInt(id, 10)
}
