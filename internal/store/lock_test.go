// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestWriteTxTakesLockUpFront(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	a, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	b, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := a.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	errA := make(chan error, 1)
	go func() {
		errA <- a.WithTx(ctx, func(tx *Tx) error {
			if _, err := tx.GetSeries(ctx, 1); err != nil { // read first, then write
				return err
			}
			close(started)
			time.Sleep(300 * time.Millisecond)
			return tx.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "A", Kind: TitleUser, Normalized: "a"})
		})
	}()
	<-started
	errB := b.WithTx(ctx, func(tx *Tx) error {
		if _, err := tx.GetSeries(ctx, 1); err != nil {
			return err
		}
		return tx.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: "B", Kind: TitleUser, Normalized: "b"})
	})
	if errB != nil {
		t.Fatalf("second writer: %v", errB)
	}
	if err := <-errA; err != nil {
		t.Fatalf("first writer: %v", err)
	}
}

func TestConcurrentMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := CreateAt(ctx, dir, 0); err != nil { // no migration applied yet
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stores := make([]*Store, 4)
	errs := make([]error, len(stores))
	for i := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stores[i], errs[i] = Open(ctx, dir)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		defer func() { _ = stores[i].Close() }()
	}
	var dup int
	if err := stores[0].read.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT version FROM schema_migrations GROUP BY version HAVING COUNT(*) > 1)`).Scan(&dup); err != nil {
		t.Fatal(err)
	}
	if dup != 0 {
		t.Fatalf("%d versions recorded twice", dup)
	}
	ms, _ := loadMigrations()
	var n int
	if err := stores[0].read.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != len(ms) {
		t.Fatalf("schema_migrations rows = %d, %v; want %d", n, err, len(ms))
	}
}

func TestDataDirWithSpecialCharacters(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "a#b?c%d")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, dbFile)); err != nil {
		t.Fatalf("database not created in the directory: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "backup.db")
	if err := VacuumInto(ctx, dir, dest); err != nil {
		t.Fatal(err)
	}
	if v, problems, err := Inspect(ctx, dest); err != nil || len(problems) > 0 || v == 0 {
		t.Fatalf("inspect backup = %d, %v, %v", v, problems, err)
	}
	bdb, err := sql.Open("sqlite", dsn(dest, url.Values{"mode": {"ro"}, "immutable": {"1"}}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bdb.Close() }()
	var n int
	if err := bdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM series WHERE id = 1`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("series not in the backup: %d, %v", n, err)
	}
}

func TestReplaceTitlesKeepsUserAndFolderRows(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []TitleKind{TitleUser, TitleFolder} {
		title := "Mine " + string(k)
		if err := s.UpsertTitle(ctx, SeriesTitle{SeriesID: 1, Title: title, Kind: k, Normalized: "x"}); err != nil {
			t.Fatal(err)
		}
		same := []SeriesTitle{{Title: title, Normalized: "x", Provider: "anilist"}}
		if err := s.ReplaceTitles(ctx, 1, TitleMain, same); err != nil {
			t.Fatal(err)
		}
		if err := s.ReplaceTitles(ctx, 1, TitleMain, []SeriesTitle{{Title: "Other " + string(k), Normalized: "o"}}); err != nil {
			t.Fatal(err)
		}
		ts, err := s.ListTitles(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, x := range ts {
			if x.Title == title {
				found = x.Kind == k && x.Provider == ""
			}
		}
		if !found {
			t.Fatalf("%s row lost or changed: %+v", k, ts)
		}
	}
}
