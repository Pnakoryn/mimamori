// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Release is a torrent seen on a source, keyed by info hash.
type Release struct {
	InfoHash  string
	Source    string
	Title     string
	Link      string
	ViewURL   string
	Size      int64
	Seeders   int
	Leechers  int
	Trusted   bool
	Remake    bool
	PubDate   *time.Time
	FirstSeen time.Time
	LastSeen  time.Time
}

// UpsertRelease inserts r or, if its info hash is known, refreshes the volatile
// fields (title, links, seeders, leechers, flags) and last_seen. first_seen and
// recognition results (series, episodes, parsed data) are kept.
func (r *repo) UpsertRelease(ctx context.Context, rel Release, now time.Time) error {
	var pub any
	if rel.PubDate != nil {
		pub = rel.PubDate.Unix()
	}
	_, err := r.w.ExecContext(ctx, `INSERT INTO releases
		(infohash, source, title, link, view_url, size, seeders, leechers, trusted, remake, pub_date, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(infohash) DO UPDATE SET
			source = excluded.source, title = excluded.title, link = excluded.link,
			view_url = excluded.view_url, size = excluded.size, seeders = excluded.seeders,
			leechers = excluded.leechers, trusted = excluded.trusted, remake = excluded.remake,
			pub_date = excluded.pub_date, last_seen = excluded.last_seen`,
		rel.InfoHash, rel.Source, rel.Title, rel.Link, rel.ViewURL, rel.Size, rel.Seeders, rel.Leechers,
		rel.Trusted, rel.Remake, pub, now.Unix(), now.Unix())
	if err != nil {
		return fmt.Errorf("store: upsert release %q: %w", rel.InfoHash, err)
	}
	return nil
}

// GetRelease returns the release with the given info hash, or ErrNotFound.
func (r *repo) GetRelease(ctx context.Context, infoHash string) (Release, error) {
	var (
		rel         Release
		pub         sql.NullInt64
		first, last int64
	)
	err := r.r.QueryRowContext(ctx, `SELECT infohash, source, title, link, view_url, size, seeders, leechers,
		trusted, remake, pub_date, first_seen, last_seen FROM releases WHERE infohash = ?`, infoHash).
		Scan(&rel.InfoHash, &rel.Source, &rel.Title, &rel.Link, &rel.ViewURL, &rel.Size, &rel.Seeders,
			&rel.Leechers, &rel.Trusted, &rel.Remake, &pub, &first, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return Release{}, ErrNotFound
	}
	if err != nil {
		return Release{}, fmt.Errorf("store: get release %q: %w", infoHash, err)
	}
	if pub.Valid {
		t := time.Unix(pub.Int64, 0).UTC()
		rel.PubDate = &t
	}
	rel.FirstSeen, rel.LastSeen = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC()
	return rel, nil
}
