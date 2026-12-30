// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SearchState is the backfill search state of one series (search_state table).
type SearchState struct {
	SeriesID int64
	// Attempts counts the targeted searches in a row that found nothing usable.
	Attempts     int
	LastSearchAt time.Time
	// NextSearchAt is when the next targeted search may run.
	NextSearchAt time.Time
	// Wanted are the wanted episodes at the last search; new ones reset the backoff.
	Wanted []int
	Note   string
}

// NewWanted reports whether an episode of wanted was not wanted at the last search, which
// makes a backed-off series searchable again (a new episode aired).
func (s SearchState) NewWanted(wanted []int) bool {
	for _, e := range wanted {
		if !slices.Contains(s.Wanted, e) {
			return true
		}
	}
	return false
}

// BacksOff reports whether the backoff holds the targeted search of a series with these
// wanted episodes at now: the planner skips it, and the series waits until NextSearchAt.
func (s SearchState) BacksOff(wanted []int, now time.Time) bool {
	return now.Before(s.NextSearchAt) && !s.NewWanted(wanted)
}

// SaveSearchState inserts or replaces the state of st.SeriesID.
func (r *repo) SaveSearchState(ctx context.Context, st SearchState) error {
	wanted := st.Wanted
	if wanted == nil {
		wanted = []int{}
	}
	b, err := json.Marshal(wanted)
	if err != nil {
		return fmt.Errorf("store: save search state: %w", err)
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO search_state
		(series_id, attempts, last_search_at, next_search_at, wanted_json, note) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(series_id) DO UPDATE SET attempts = excluded.attempts,
			last_search_at = excluded.last_search_at, next_search_at = excluded.next_search_at,
			wanted_json = excluded.wanted_json, note = excluded.note`,
		st.SeriesID, st.Attempts, st.LastSearchAt.Unix(), st.NextSearchAt.Unix(), string(b), st.Note); err != nil {
		return fmt.Errorf("store: save search state %d: %w", st.SeriesID, err)
	}
	return nil
}

// ListSearchStates returns the search state of every series that has one, by series ID.
func (r *repo) ListSearchStates(ctx context.Context) (map[int64]SearchState, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT series_id, attempts, last_search_at, next_search_at,
		wanted_json, note FROM search_state`)
	if err != nil {
		return nil, fmt.Errorf("store: list search states: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]SearchState{}
	for rows.Next() {
		var (
			st         SearchState
			last, next int64
			wanted     string
		)
		if err := rows.Scan(&st.SeriesID, &st.Attempts, &last, &next, &wanted, &st.Note); err != nil {
			return nil, fmt.Errorf("store: list search states: %w", err)
		}
		st.LastSearchAt, st.NextSearchAt = time.Unix(last, 0).UTC(), time.Unix(next, 0).UTC()
		if err := json.Unmarshal([]byte(wanted), &st.Wanted); err != nil {
			return nil, fmt.Errorf("store: search state %d: %w", st.SeriesID, err)
		}
		out[st.SeriesID] = st
	}
	return out, rows.Err()
}

// ReleaseMatch is what recognition made of a release, stored next to it.
type ReleaseMatch struct {
	// SeriesID is nil when the release was not identified.
	SeriesID     *int64
	EpFrom, EpTo *int
	IsBatch      bool
	Confidence   float64
	// Parsed is the parsed name, stored as JSON in parsed_json.
	Parsed any
}

// SetReleaseMatch records the recognition result of a stored release. MaxReleaseEpisode
// and ListRecentReleases read it.
func (r *repo) SetReleaseMatch(ctx context.Context, infoHash string, m ReleaseMatch) error {
	parsed := "{}"
	if m.Parsed != nil {
		b, err := json.Marshal(m.Parsed)
		if err != nil {
			return fmt.Errorf("store: set release match: %w", err)
		}
		parsed = string(b)
	}
	return r.mustAffect(ctx, `UPDATE releases SET series_id = ?, ep_from = ?, ep_to = ?, is_batch = ?,
		confidence = ?, parsed_json = ? WHERE infohash = ?`,
		m.SeriesID, m.EpFrom, m.EpTo, m.IsBatch, m.Confidence, parsed, infoHash)
}

// ReleaseEpisodes returns the episode range recognition found for a release; both are nil
// when it has none (not identified, or no episode in its name).
func (r *repo) ReleaseEpisodes(ctx context.Context, infoHash string) (from, to *int, err error) {
	var f, t sql.NullInt64
	err = r.r.QueryRowContext(ctx, `SELECT ep_from, ep_to FROM releases WHERE infohash = ?`, infoHash).Scan(&f, &t)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store: release episodes: %w", err)
	}
	return nullInt(f), nullInt(t), nil
}

// ListRecentReleases returns the releases identified as one of seriesIDs that a source
// reported at or after since, newest first.
func (r *repo) ListRecentReleases(ctx context.Context, seriesIDs []int64, since time.Time) ([]Release, error) {
	if len(seriesIDs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(seriesIDs)+1)
	for _, id := range seriesIDs {
		args = append(args, id)
	}
	args = append(args, since.Unix())
	marks := strings.TrimSuffix(strings.Repeat("?,", len(seriesIDs)), ",")
	return r.queryReleases(ctx, `WHERE series_id IN (`+marks+`) AND last_seen >= ? ORDER BY last_seen DESC, infohash`, args...)
}

// ListUnidentifiedReleases returns the releases tied to no series that a source reported at
// or after since, newest first, at most limit of them.
func (r *repo) ListUnidentifiedReleases(ctx context.Context, since time.Time, limit int) ([]Release, error) {
	return r.queryReleases(ctx, `WHERE series_id IS NULL AND last_seen >= ?
		ORDER BY last_seen DESC, infohash LIMIT ?`, since.Unix(), limit)
}

// queryReleases lists releases by the rest of the query, where.
func (r *repo) queryReleases(ctx context.Context, where string, args ...any) ([]Release, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT infohash, source, title, link, view_url, size, seeders,
		leechers, trusted, remake, pub_date, first_seen, last_seen FROM releases `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list releases: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Release
	for rows.Next() {
		var (
			rel         Release
			pub         sql.NullInt64
			first, last int64
		)
		if err := rows.Scan(&rel.InfoHash, &rel.Source, &rel.Title, &rel.Link, &rel.ViewURL, &rel.Size,
			&rel.Seeders, &rel.Leechers, &rel.Trusted, &rel.Remake, &pub, &first, &last); err != nil {
			return nil, fmt.Errorf("store: list releases: %w", err)
		}
		if pub.Valid {
			t := time.Unix(pub.Int64, 0).UTC()
			rel.PubDate = &t
		}
		rel.FirstSeen, rel.LastSeen = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC()
		out = append(out, rel)
	}
	return out, rows.Err()
}
