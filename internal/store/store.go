// SPDX-License-Identifier: GPL-3.0-or-later

// Package store is the SQLite persistence layer (modernc.org/sqlite, CGO-free).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

// ErrSchemaNewer is returned when the database was migrated by a newer binary.
var ErrSchemaNewer = errors.New("store: database schema is newer than this binary")

const dbFile = "mimamori.db"

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// repo holds the typed repository methods. A Store reads from the reader
// pool and writes through the single writer; a Tx uses its transaction for both.
type repo struct {
	r, w querier
}

// Store owns the database handles. Use Open to create one.
type Store struct {
	repo
	read, write *sql.DB
	// gen is the write generation: bumped after every successful write through the writer
	// (a statement outside a transaction, or a WithTx commit). Read it with Generation.
	gen *atomic.Uint64
}

// Generation is the write generation of this process: it changes after every write committed
// through this Store, so a view computed at one generation is current while it stays the same
// (docs/DESIGN.md, "Cached views"). Writes by another process (a CLI command on the same
// database) do not change it.
func (s *Store) Generation() uint64 { return s.gen.Load() }

// changed reports whether a statement may have changed a row: one that reports no affected
// rows did not (the approval expiry, run on every read of the queue, mostly changes nothing).
func changed(res sql.Result) bool {
	n, err := res.RowsAffected()
	return err != nil || n != 0
}

// countingWriter is the writer outside a transaction: a successful statement that changed a
// row bumps the generation. Reads through the writer (the few that must see the write lock) do not.
type countingWriter struct {
	*sql.DB
	gen *atomic.Uint64
}

func (c countingWriter) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := c.DB.ExecContext(ctx, query, args...)
	if err == nil && changed(res) {
		c.gen.Add(1)
	}
	return res, err
}

// Open opens (creating if needed) the database in dataDir, applies pending
// migrations and returns a ready Store.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("store: create data dir: %w", err)
	}
	path := filepath.Join(dataDir, dbFile)

	write, err := openDB(ctx, path, true)
	if err != nil {
		return nil, err
	}
	// Migrate before opening the readers so they see the final schema.
	if err := migrate(ctx, write); err != nil {
		_ = write.Close()
		return nil, err
	}
	read, err := openDB(ctx, path, false)
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	s := &Store{read: read, write: write, gen: new(atomic.Uint64)}
	s.r, s.w = read, countingWriter{write, s.gen}
	return s, nil
}

func openDB(ctx context.Context, path string, writer bool) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	if writer {
		// Freed pages are zeroed, so a replaced or cleared secret does not linger in the file.
		q.Add("_pragma", "secure_delete(1)")
		// Take the write lock when a transaction begins: a deferred one that read first fails
		// at once with "database is locked" if another process commits in between.
		q.Set("_txlock", "immediate")
	} else {
		q.Add("_pragma", "query_only(1)")
	}
	db, err := sql.Open("sqlite", dsn(path, q))
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	if writer {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(4)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	return db, nil
}

// Close closes both connection pools.
func (s *Store) Close() error {
	return errors.Join(s.read.Close(), s.write.Close())
}

// Vacuum rebuilds the database file without its free pages, so it shrinks after a large
// delete. It holds the write lock while it copies the live data.
func (s *Store) Vacuum(ctx context.Context) error {
	if _, err := s.write.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("store: vacuum: %w", err)
	}
	return nil
}

// IntegrityCheck runs SQLite's integrity_check and returns the problems it
// reports; an empty result means the database is healthy.
func (s *Store) IntegrityCheck(ctx context.Context) ([]string, error) {
	rows, err := s.read.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return nil, fmt.Errorf("store: integrity check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, fmt.Errorf("store: integrity check: %w", err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	return problems, rows.Err()
}

// Tx is the transactional view of the store passed to WithTx callbacks.
type Tx struct {
	repo
}

// WithTx runs fn in a write transaction, committing if fn returns nil and
// rolling back otherwise (including on panic). Reads inside fn see its own writes.
func (s *Store) WithTx(ctx context.Context, fn func(tx *Tx) error) (err error) {
	sqlTx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = sqlTx.Rollback()
			panic(p)
		}
		if err != nil {
			if rbErr := sqlTx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				err = errors.Join(err, rbErr)
			}
		}
	}()
	if err = fn(&Tx{repo{r: sqlTx, w: sqlTx}}); err != nil {
		return err
	}
	if err = sqlTx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	s.gen.Add(1)
	return nil
}
