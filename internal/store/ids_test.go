// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// mergeFixture is a database with two entries of one show (154587 and 182255) and every kind of
// row that refers to a series.
var mergeFixture = []string{
	`INSERT INTO series (id, title_romaji, format, airing_status, episodes, list_status, progress,
		folder_path, folder_locked, monitored, updated_at) VALUES
		(154587, 'Sousou no Frieren', 'TV', 'FINISHED', 28, 'CURRENT', 10, 'Frieren', 1, 1, 1),
		(182255, 'Sousou no Frieren 2nd Season', 'TV', 'RELEASING', NULL, 'PLANNING', 0, NULL, 0, 1, 1),
		(21, 'ONE PIECE', 'TV', 'RELEASING', NULL, 'CURRENT', 1100, NULL, 0, 1, 1)`,
	`INSERT INTO external_ids (namespace, external_id, series_id, source, entry, updated_at) VALUES
		('anilist', '154587', 154587, 'list:anilist', 1, 1), ('mal', '52991', 154587, 'offline-db', 0, 1),
		('anilist', '182255', 182255, 'list:anilist', 1, 1), ('mal', '59978', 182255, 'offline-db', 0, 1),
		('anilist', '21', 21, 'list:anilist', 1, 1)`,
	`INSERT INTO series_titles (series_id, title, kind, normalized) VALUES
		(154587, 'Sousou no Frieren', 'main', 'sousou no frieren'),
		(154587, 'Frieren', 'user', 'frieren'),
		(182255, 'Sousou no Frieren 2nd Season', 'main', 'sousou no frieren 2nd season')`,
	`INSERT INTO series_relations (series_id, namespace, related_id, relation_type) VALUES
		(154587, 'anilist', '182255', 'SEQUEL'), (182255, 'anilist', '154587', 'PREQUEL'), (154587, 'anilist', '170068', 'SIDE_STORY')`,
	`INSERT INTO series_queries (series_id, query) VALUES (154587, 'Frieren')`,
	`INSERT INTO ignore_patterns (series_id, pattern) VALUES (0, 'CamRip'), (21, 'Dub')`,
	`INSERT INTO pins (kind, key, series_id, created_at) VALUES ('prefix', 'frieren', 154587, 1)`,
	`INSERT INTO library_folders (path, series_id, confidence, method, suggestion, candidates, scanned_at) VALUES
		('Frieren', 154587, 1, 'manual', NULL, '', 1),
		('Frieren S2', NULL, 0.7, 'none', 182255, '154587,182255', 1)`,
	`INSERT INTO local_files (series_id, path, size, ep_from, ep_to, status, folder_series_id, suggestion, scanned_at) VALUES
		(154587, 'Frieren/01.mkv', 1, 1, 1, 'present', 154587, NULL, 1),
		(NULL, 'Frieren S2/01.mkv', 1, 1, 1, 'unknown', NULL, 182255, 1)`,
	`INSERT INTO releases (infohash, source, title, series_id, ep_from, ep_to, first_seen, last_seen) VALUES
		('aa', 'nyaa', '[SubsPlease] Sousou no Frieren - 02 (1080p)', 154587, 2, 2, 1, 1)`,
	`INSERT INTO runs (id, kind, started_at) VALUES (1, 'run', 1)`,
	`INSERT INTO decisions (run_id, infohash, series_id, verdict) VALUES (1, 'aa', 154587, 'picked')`,
	`INSERT INTO downloads (infohash, series_id, ep_from, ep_to, state, added_at) VALUES ('aa', 154587, 2, 2, 'completed', 1)`,
	`INSERT INTO episode_state (series_id, episode, state, actor, updated_at) VALUES
		(154587, 1, 'on_disk', 'library', 1), (154587, 2, 'acquired_removed', 'dispatch', 1)`,
	`INSERT INTO episode_history (series_id, episode, to_state, actor, at) VALUES
		(154587, 1, 'on_disk', 'library', 1), (154587, 2, 'acquired_removed', 'dispatch', 1)`,
	`INSERT INTO approvals (series_id, infohash, title, status, created_at, expires_at) VALUES
		(182255, 'bb', '[SubsPlease] Sousou no Frieren S2 - 01 (1080p)', 'pending', 1, 2)`,
	`INSERT INTO series_gates (series_id, gates_json, updated_at) VALUES (21, '{"list_progress":{"enabled":true}}', 1)`,
	`INSERT INTO search_state (series_id, attempts, last_search_at, next_search_at) VALUES (182255, 2, 1, 2)`,
	`INSERT INTO rules (name, action, scope_series_json) VALUES ('frieren only', 'require', '[154587]')`,
	`INSERT INTO group_priority (group_name, rank, scope_series_id) VALUES ('SubsPlease', 1, 0), ('Erai-raws', 1, 154587)`,
	`INSERT INTO settings (key, value_json) VALUES ('rules.ranking', '{"media":{"series":{"154587":{"audio":["ja"]}}}}')`,
}

func TestNewSeriesID(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if id, err := s.NewSeriesID(ctx, 154587); err != nil || id != 154587 {
		t.Fatalf("free AniList ID: %d, %v", id, err)
	}
	if err := s.UpsertSeries(ctx, Series{ID: 154587}); err != nil {
		t.Fatal(err)
	}
	if id, err := s.NewSeriesID(ctx, 154587); err != nil || id != FirstAllocatedID {
		t.Fatalf("taken AniList ID: %d, %v", id, err)
	}
	if id, _ := s.NewSeriesID(ctx, 0); id != FirstAllocatedID {
		t.Fatalf("no AniList ID: %d", id)
	}
	if err := s.UpsertSeries(ctx, Series{ID: FirstAllocatedID}); err != nil {
		t.Fatal(err)
	}
	if id, _ := s.NewSeriesID(ctx, 0); id != FirstAllocatedID+1 {
		t.Fatalf("next allocated: %d", id)
	}
}

func TestExternalIDsAndConflicts(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		if err := s.UpsertSeries(ctx, Series{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutExternalID(ctx, ExternalID{Namespace: "mal", ID: "5", SeriesID: 1, Source: "list:mal"}); err != nil {
		t.Fatal(err)
	}
	if sid, err := s.SeriesOfExternalID(ctx, "mal", "5"); err != nil || sid != 1 {
		t.Fatalf("mal:5 -> %d, %v", sid, err)
	}
	if _, err := s.SeriesOfExternalID(ctx, "mal", "6"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown ID: %v", err)
	}
	// Putting it again moves it.
	if err := s.PutExternalID(ctx, ExternalID{Namespace: "mal", ID: "5", SeriesID: 2, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.ExternalIDsOf(ctx, 2); len(ids) != 1 || ids[0].Source != "user" {
		t.Fatalf("ids of 2 = %+v", ids)
	}

	c := IDConflict{Kind: ConflictTaken, Namespace: "mal", ExternalID: "5", SeriesID: 1, OtherSeriesID: 2,
		Source: "list:mal", Hold: true, Detail: "mal:5 is series 2"}
	got, err := s.RecordIDConflict(ctx, c)
	if err != nil || got.ID == 0 || got.Status != ConflictOpen {
		t.Fatalf("record = %+v, %v", got, err)
	}
	held, _ := s.HeldSeries(ctx)
	if len(held[1]) != 1 || len(held[2]) != 1 || !strings.Contains(held[1][0], "mal:5 is series 2") {
		t.Fatalf("held = %v", held)
	}
	// Recording it again keeps one row; a dismissed one stays dismissed.
	if err := s.SetIDConflictStatus(ctx, got.ID, ConflictDismissed, "kept apart"); err != nil {
		t.Fatal(err)
	}
	again, _ := s.RecordIDConflict(ctx, c)
	if again.ID != got.ID || again.Status != ConflictDismissed {
		t.Fatalf("again = %+v", again)
	}
	if held, _ := s.HeldSeries(ctx); len(held) != 0 {
		t.Fatalf("dismissed conflict holds %v", held)
	}
	// A resolved one that comes back opens again.
	_ = s.SetIDConflictStatus(ctx, got.ID, ConflictResolved, "detached")
	if again, _ := s.RecordIDConflict(ctx, c); again.Status != ConflictOpen || again.Resolution != "" {
		t.Fatalf("reopened = %+v", again)
	}

	if err := s.RejectExternalID(ctx, "mal", "5", 1); err != nil {
		t.Fatal(err)
	}
	if rs, _ := s.ListRejections(ctx); len(rs) != 1 || rs[0] != (Rejection{"mal", "5", 1}) {
		t.Fatalf("rejections = %+v", rs)
	}
	// Deleting a series drops its mappings.
	if err := s.DeleteSeries(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SeriesOfExternalID(ctx, "mal", "5"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mapping survived its series: %v", err)
	}
}

func TestMergeSeries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// Series 182255 is merged into 154587 (as if they were one show tracked twice); both
	// have rows of every kind.
	extra := []string{
		`INSERT INTO series_titles (series_id, title, kind, normalized) VALUES (182255, 'Frieren', 'user', 'frieren')`,
		`INSERT INTO episode_state (series_id, episode, state, actor, updated_at) VALUES
			(182255, 2, 'wanted', 'user', 1), (182255, 3, 'downloading', 'dispatch', 1)`,
		`INSERT INTO series_gates (series_id, gates_json, updated_at) VALUES (182255, '{}', 1)`,
		`INSERT INTO rules (name, action, scope_series_json) VALUES ('both', 'require', '[182255, 154587, 21]')`,
		`INSERT INTO group_priority (group_name, rank, scope_series_id) VALUES ('Erai-raws', 2, 182255), ('ASW', 1, 182255)`,
		`INSERT INTO settings (key, value_json) VALUES ('x', '1')`,
		`UPDATE settings SET value_json = '{"media":{"series":{"182255":{"audio":["en"]},"21":{"audio":["ja"]}}}}' WHERE key = 'rules.ranking'`,
	}
	s := mustOpen(t, dir)
	defer func() { _ = s.Close() }()
	for _, q := range append(mergeFixture, extra...) {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := s.RecordIDConflict(ctx, IDConflict{Kind: ConflictTaken, Namespace: "kitsu", ExternalID: "9",
		SeriesID: 154587, OtherSeriesID: 182255, Source: "list:kitsu", Hold: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(ctx, func(tx *Tx) error { return tx.MergeSeries(ctx, 154587, 182255) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSeries(ctx, 182255); !errors.Is(err, ErrNotFound) {
		t.Fatalf("merged series still there: %v", err)
	}
	var fk int
	if err := s.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("foreign key violations: %d, %v", fk, err)
	}
	// Nothing refers to the merged series any more.
	for table, cols := range seriesRefs {
		for _, col := range cols {
			var n int
			q := `SELECT COUNT(*) FROM ` + table + ` WHERE ` + col + ` = 182255`
			if col == "candidates" || col == "scope_series_json" {
				q = `SELECT COUNT(*) FROM ` + table + ` WHERE ` + col + ` LIKE '%182255%'`
			}
			if err := s.r.QueryRowContext(ctx, q).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s.%s: %d rows still name 182255 (%v)", table, col, n, err)
			}
		}
	}
	var raw string
	_ = s.r.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = 'rules.ranking'`).Scan(&raw)
	if strings.Contains(raw, "182255") || !strings.Contains(raw, `"154587"`) {
		t.Errorf("media overrides = %s", raw)
	}
	// into's rows win where both have one; from's others moved; the history of both is kept.
	recs, _ := s.ListEpisodeStates(ctx, 154587)
	states := map[int]EpisodeState{}
	for _, r := range recs {
		states[r.Episode] = r.State
	}
	if states[1] != "on_disk" || states[2] != "acquired_removed" || states[3] != "downloading" {
		t.Errorf("ledger = %v", states)
	}
	if ids, _ := s.ExternalIDsOf(ctx, 154587); len(ids) != 4 {
		t.Errorf("external IDs = %+v", ids)
	}
	if as, _ := s.ListApprovals(ctx, 0); len(as) != 1 || as[0].SeriesID != 154587 {
		t.Errorf("approvals = %+v", as)
	}
	var cands string
	_ = s.r.QueryRowContext(ctx, `SELECT candidates FROM library_folders WHERE path = 'Frieren S2'`).Scan(&cands)
	if cands != "154587" {
		t.Errorf("candidates = %q", cands)
	}
	var scope string
	_ = s.r.QueryRowContext(ctx, `SELECT scope_series_json FROM rules WHERE name = 'both'`).Scan(&scope)
	if scope != "[154587,21]" {
		t.Errorf("scope = %s", scope)
	}
	if cs, _ := s.ListIDConflicts(ctx, ConflictOpen); len(cs) != 0 {
		t.Errorf("open conflicts = %+v", cs) // the kitsu one is settled by the merge
	}
	if err := s.WithTx(ctx, func(tx *Tx) error { return tx.MergeSeries(ctx, 21, 21) }); err == nil {
		t.Error("merged a series into itself")
	}
}

// TestMergeCoversEverySeriesColumn fails when a table gains a column that refers to a
// series and MergeSeries does not know it.
func TestMergeCoversEverySeriesColumn(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	rows, err := s.r.QueryContext(ctx, `SELECT m.name, p.name FROM sqlite_master m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name <> 'series' AND (p.name LIKE '%series%' OR p.name IN ('suggestion', 'candidates'))`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(seriesRefs[table], col) {
			t.Errorf("%s.%s refers to a series; add it to seriesRefs and MergeSeries", table, col)
		}
	}
}

func TestUpsertSeriesKeepsLastAired(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	at := time.Unix(1_700_000_000, 0).UTC()
	five, six := 5, 6
	sr := Series{ID: 42, TitleRomaji: "X", NextAiringEp: &five, NextAiringAt: &at}
	if err := s.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSeries(ctx, sr); err != nil { // unchanged: nothing is copied
		t.Fatal(err)
	}
	if got, _ := s.GetSeries(ctx, 42); got.LastAiredEp != nil {
		t.Fatalf("last aired %v before AniList moved on", *got.LastAiredEp)
	}
	later := at.Add(7 * 24 * time.Hour)
	sr.NextAiringEp, sr.NextAiringAt = &six, &later
	if err := s.UpsertSeries(ctx, sr); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSeries(ctx, 42)
	if err != nil || got.LastAiredEp == nil || *got.LastAiredEp != 5 || got.LastAiredAt == nil || !got.LastAiredAt.Equal(at) {
		t.Fatalf("last aired = %+v, %v; want 5 at %v", got, err, at)
	}
}

func TestPickID(t *testing.T) {
	ids := []ExternalID{{Namespace: "mal", ID: "1", Entry: true}, {Namespace: "anilist", ID: "5"}, {Namespace: "anilist", ID: "9", Entry: true}, {Namespace: "anilist", ID: "7", Entry: true}}
	if e, ok := PickID(ids, "anilist"); !ok || e.ID != "9" {
		t.Errorf("entry: %+v %v", e, ok)
	}
	if e, ok := PickID(ids[:2], "anilist"); !ok || e.ID != "5" {
		t.Errorf("no entry: %+v %v", e, ok)
	}
	if _, ok := PickID(ids, "kitsu"); ok {
		t.Error("kitsu found")
	}
}
