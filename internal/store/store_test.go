// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The migrated empty database openTemp copies: storetest does the same for other packages,
// but importing it here would be a cycle. The migration tests open t.TempDir() directly.
var (
	migratedOnce sync.Once
	migratedDB   []byte
	migratedErr  error
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	migratedOnce.Do(func() {
		dir, err := os.MkdirTemp("", "store-template-")
		if err != nil {
			migratedErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		s, err := Open(ctx, dir)
		if err != nil {
			migratedErr = err
			return
		}
		// Closing the last connection checkpoints the WAL into the main file.
		if migratedErr = s.Close(); migratedErr == nil {
			migratedDB, migratedErr = os.ReadFile(filepath.Join(dir, dbFile))
		}
	})
	if migratedErr != nil {
		t.Fatal(migratedErr)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, dbFile), migratedDB, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func ptr[T any](v T) *T { return &v }

func TestMigrationsIdempotent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		s, err := Open(ctx, dir)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		ms, err := loadMigrations()
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.SchemaVersion(ctx)
		if err != nil || v != ms[len(ms)-1].version {
			t.Fatalf("schema version = %d, %v; want %d", v, err, ms[len(ms)-1].version)
		}
		var n int
		if err := s.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(ms) {
			t.Fatalf("schema_migrations rows = %d, %v; want %d", n, err, len(ms))
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewerSchemaRejected(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if _, err := s.write.ExecContext(ctx, `INSERT INTO schema_migrations VALUES (99, 'future', 0)`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(ctx, dir); err == nil {
		t.Fatal("expected error opening a newer schema")
	}
}

func mustOpen(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPragmas(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	var mode string
	if err := s.write.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	var fk int
	if err := s.write.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d, %v", fk, err)
	}
	var bt int
	if err := s.read.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&bt); err != nil || bt != 5000 {
		t.Fatalf("busy_timeout = %d, %v", bt, err)
	}
	if _, err := s.read.ExecContext(ctx, `DELETE FROM series`); err == nil {
		t.Fatal("reader pool accepted a write")
	}
}

func TestSeriesUpsert(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	at := time.Unix(1_700_000_000, 0).UTC()
	in := Series{
		ID: 1, TitleRomaji: "Foo", Episodes: ptr(12),
		NextAiringEp: ptr(3), NextAiringAt: &at, ListStatus: "CURRENT", Progress: 2, Monitored: true,
	}
	if err := s.UpsertSeries(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSeries(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.TitleRomaji != "Foo" || *got.Episodes != 12 || !got.NextAiringAt.Equal(at) ||
		got.SeasonYear != nil || got.FolderPath != nil || !got.Monitored || got.UpdatedAt.IsZero() {
		t.Fatalf("unexpected row: %+v", got)
	}

	// User-owned fields survive an AniList re-sync.
	if err := s.SetSeriesFolder(ctx, 1, ptr("/mnt/anime/Foo"), true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSeriesMonitored(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	in.TitleRomaji, in.Progress, in.Episodes, in.Monitored = "Foo 2", 5, nil, true
	if err := s.UpsertSeries(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSeries(ctx, 1)
	if got.TitleRomaji != "Foo 2" || got.Progress != 5 || got.Episodes != nil {
		t.Fatalf("sync fields not updated: %+v", got)
	}
	if got.FolderPath == nil || *got.FolderPath != "/mnt/anime/Foo" || !got.FolderLocked || got.Monitored {
		t.Fatalf("user-owned fields overwritten: %+v", got)
	}

	list, err := s.ListSeries(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %d, %v", len(list), err)
	}
	if _, err := s.GetSeries(ctx, 404); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing = %v", err)
	}
	if err := s.SetSeriesMonitored(ctx, 404, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("set missing = %v", err)
	}
}

func TestTitlesAndRelationsCascade(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		if err := s.UpsertSeries(ctx, Series{ID: id, Monitored: true}); err != nil {
			t.Fatal(err)
		}
	}
	err := s.WithTx(ctx, func(tx *Tx) error {
		if err := tx.ReplaceTitles(ctx, 1, TitleSynonym, []SeriesTitle{
			{Title: "Alpha", Normalized: "alpha"}, {Title: "Beta", Normalized: "beta"},
		}); err != nil {
			return err
		}
		if err := tx.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "Main", Kind: TitleMain, Normalized: "main"}); err != nil {
			return err
		}
		if err := tx.UpsertTitle(ctx, SeriesTitle{SeriesID: 2, Title: "Other", Kind: TitleUser, Normalized: "other"}); err != nil {
			return err
		}
		return tx.ReplaceRelations(ctx, 1, []Relation{
			{Namespace: "anilist", RelatedID: "2", RelationType: "SEQUEL"},
			{Namespace: "anilist", RelatedID: "999", RelationType: "SIDE_STORY"},
			{Namespace: "anilist", RelatedID: "2", RelationType: "SEQUEL"}, // duplicate is ignored
			{Namespace: "mal", RelatedID: "2", RelationType: "SEQUEL"},     // another namespace is another entry
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	// Replacing synonyms leaves other kinds alone and drops stale entries.
	if err := s.ReplaceTitles(ctx, 1, TitleSynonym, []SeriesTitle{{Title: "Gamma", Normalized: "gamma"}}); err != nil {
		t.Fatal(err)
	}
	ts, _ := s.ListTitles(ctx, 1)
	if len(ts) != 2 || ts[0].Title != "Gamma" || ts[1].Title != "Main" {
		t.Fatalf("titles = %+v", ts)
	}
	all, _ := s.ListAllTitles(ctx)
	if len(all) != 3 {
		t.Fatalf("all titles = %d", len(all))
	}
	// Upsert updates kind/normalized.
	if err := s.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "Gamma", Kind: TitleUser, Normalized: "g"}); err != nil {
		t.Fatal(err)
	}
	ts, _ = s.ListTitles(ctx, 1)
	if ts[0].Kind != TitleUser || ts[0].Normalized != "g" {
		t.Fatalf("title not updated: %+v", ts[0])
	}
	if err := s.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "x", Kind: "bogus"}); err == nil {
		t.Fatal("invalid kind accepted")
	}
	if err := s.UpsertTitle(ctx, SeriesTitle{SeriesID: 77, Title: "x", Kind: TitleMain}); err == nil {
		t.Fatal("title for missing series accepted (foreign keys off?)")
	}

	rels, _ := s.ListRelations(ctx, 1)
	if len(rels) != 3 {
		t.Fatalf("relations = %+v", rels)
	}
	to, _ := s.ListRelationsTo(ctx, "anilist", "2")
	if len(to) != 1 || to[0].SeriesID != 1 || to[0].Namespace != "anilist" {
		t.Fatalf("reverse relations = %+v", to)
	}
	if all, err := s.ListAllRelations(ctx); err != nil || len(all) != 3 {
		t.Fatalf("all relations = %+v, %v", all, err)
	}

	if err := s.DeleteSeries(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if ts, _ := s.ListTitles(ctx, 1); len(ts) != 0 {
		t.Fatalf("titles not cascaded: %+v", ts)
	}
	if rels, _ := s.ListRelations(ctx, 1); len(rels) != 0 {
		t.Fatalf("relations not cascaded: %+v", rels)
	}
	if ts, _ := s.ListTitles(ctx, 2); len(ts) != 1 {
		t.Fatalf("other series' titles affected: %+v", ts)
	}
	if err := s.DeleteSeries(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestWithTxRollback(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	boom := errors.New("boom")
	err := s.WithTx(ctx, func(tx *Tx) error {
		if err := tx.UpsertSeries(ctx, Series{ID: 5}); err != nil {
			return err
		}
		if _, err := tx.GetSeries(ctx, 5); err != nil {
			t.Errorf("tx cannot read own write: %v", err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.GetSeries(ctx, 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back row visible: %v", err)
	}
	// Commit path, and the store remains usable (writer connection released).
	if err := s.WithTx(ctx, func(tx *Tx) error { return tx.UpsertSeries(ctx, Series{ID: 6}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSeries(ctx, 6); err != nil {
		t.Fatal(err)
	}
}

func TestSettings(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	type prefs struct {
		Groups []string `json:"groups"`
		Min    int      `json:"min"`
	}
	var got prefs
	if err := s.GetSettingJSON(ctx, "prefs", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unset = %v", err)
	}
	if err := s.SetSettingJSON(ctx, "prefs", prefs{Groups: []string{"a"}, Min: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSettingJSON(ctx, "prefs", prefs{Groups: []string{"b", "c"}, Min: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.GetSettingJSON(ctx, "prefs", &got); err != nil || got.Min != 2 || len(got.Groups) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := s.DeleteSetting(ctx, "prefs"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSetting(ctx, "prefs"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestKVCache(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if _, err := s.CacheGet(ctx, "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("miss = %v", err)
	}
	if err := s.CacheSet(ctx, "k", []byte("v1"), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.CacheSet(ctx, "k", []byte("v2"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, err := s.CacheGet(ctx, "k"); err != nil || string(v) != "v2" {
		t.Fatalf("get = %q, %v", v, err)
	}
	// Force expiry rather than sleeping.
	if _, err := s.write.ExecContext(ctx, `UPDATE kv_cache SET expires_at = 1 WHERE key = 'k'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CacheGet(ctx, "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired get = %v", err)
	}
	if n, err := s.CachePurge(ctx); err != nil || n != 1 {
		t.Fatalf("purge = %d, %v", n, err)
	}
}

func TestFreshDatabaseAppliesEveryMigration(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	rows, err := s.r.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	for i, v := range got {
		if v != i+1 {
			t.Fatalf("applied versions %v, want 1..n without gaps", got)
		}
	}
	if len(got) == 0 {
		t.Fatal("no migration applied")
	}
	for _, table := range []string{"pins", "library_folders"} {
		var n int
		if err := s.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil || n != 1 {
			t.Errorf("table %s: %d, %v", table, n, err)
		}
	}
}

func TestLibraryFolderCandidates(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t, t.TempDir())
	defer func() { _ = s.Close() }()
	for _, f := range []LibraryFolder{
		{Path: "Tied", Method: FolderNone, Candidates: []int64{101921, 112641}, ScannedAt: time.Unix(1, 0)},
		{Path: "Plain", Method: FolderNone, ScannedAt: time.Unix(1, 0)},
	} {
		if err := s.UpsertLibraryFolder(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListLibraryFolders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "Plain" || got[0].Candidates != nil ||
		len(got[1].Candidates) != 2 || got[1].Candidates[0] != 101921 || got[1].Candidates[1] != 112641 {
		t.Fatalf("folders %+v", got)
	}
}

// Every committed write bumps the generation (a statement and a WithTx commit); a read and a
// rolled-back transaction do not.
func TestGenerationBumpsOnWrite(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	g0 := s.Generation()
	if err := s.UpsertSeries(ctx, Series{ID: 1, TitleRomaji: "A", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	g1 := s.Generation()
	if g1 == g0 {
		t.Fatal("a write did not bump the generation")
	}
	if _, err := s.ListSeries(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Generation() != g1 {
		t.Fatal("a read bumped the generation")
	}
	// A statement that changes no row (the series is tracked already) is no write.
	if err := s.MarkMonitoredTracked(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkMonitoredTracked(ctx); err != nil {
		t.Fatal(err)
	}
	if g := s.Generation(); g != g1 && g != g1+1 {
		t.Fatalf("generation %d after statements that changed at most one row", g)
	}
	g1 = s.Generation()
	if err := s.MarkMonitoredTracked(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Generation() != g1 {
		t.Fatal("a statement that changed no row bumped the generation")
	}
	if err := s.WithTx(ctx, func(tx *Tx) error { return tx.SetSeriesMonitored(ctx, 1, false) }); err != nil {
		t.Fatal(err)
	}
	g2 := s.Generation()
	if g2 == g1 {
		t.Fatal("a committed transaction did not bump the generation")
	}
	errStop := errors.New("stop")
	if err := s.WithTx(ctx, func(tx *Tx) error {
		if err := tx.SetSeriesMonitored(ctx, 1, true); err != nil {
			return err
		}
		return errStop
	}); !errors.Is(err, errStop) {
		t.Fatal(err)
	}
	if s.Generation() != g2 {
		t.Fatal("a rolled-back transaction bumped the generation")
	}
}
