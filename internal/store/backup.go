// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DBPath is the database file inside dataDir.
func DBPath(dataDir string) string { return filepath.Join(dataDir, dbFile) }

// MaxSchemaVersion is the newest schema version this binary knows.
func MaxSchemaVersion() (int, error) {
	ms, err := loadMigrations()
	if err != nil || len(ms) == 0 {
		return 0, err
	}
	return ms[len(ms)-1].version, nil
}

// VacuumInto writes a consistent snapshot of the database in dataDir to dest, which must not
// exist. It works while the service is writing (a read snapshot of the WAL database) and
// never migrates: the snapshot has the schema the running service has.
func VacuumInto(ctx context.Context, dataDir, dest string) error {
	src := DBPath(dataDir)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("store: backup: %s exists", dest)
	}
	db, err := sql.Open("sqlite", dsn(src, url.Values{"_pragma": {"busy_timeout(10000)"}}))
	if err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	// VACUUM INTO takes the target as a string literal.
	lit := "'" + strings.ReplaceAll(filepath.ToSlash(dest), "'", "''") + "'"
	if _, err := db.ExecContext(ctx, "VACUUM INTO "+lit); err != nil { //nolint:gosec // G202: VACUUM INTO takes no bind parameter; the literal is quote-escaped
		_ = os.Remove(dest)
		return fmt.Errorf("store: backup: %w", err)
	}
	return nil
}

// Inspect opens the database file at path read-only and unmodified (no WAL, no migration)
// and returns its schema version and the problems integrity_check reports.
func Inspect(ctx context.Context, path string) (schema int, problems []string, err error) {
	if _, err := os.Stat(path); err != nil {
		return 0, nil, fmt.Errorf("store: inspect: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path, url.Values{"mode": {"ro"}, "immutable": {"1"}}))
	if err != nil {
		return 0, nil, fmt.Errorf("store: inspect: %w", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return 0, nil, fmt.Errorf("store: inspect %s: %w", path, err)
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			_ = rows.Close()
			return 0, nil, fmt.Errorf("store: inspect %s: %w", path, err)
		}
		if line != "ok" {
			problems = append(problems, line)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, nil, fmt.Errorf("store: inspect %s: %w", path, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&schema); err != nil {
		return 0, problems, fmt.Errorf("store: inspect %s: not an mimamori database: %w", path, err)
	}
	return schema, problems, nil
}

// dsn builds the SQLite URI for a database file. The path is percent-encoded, so a `#`, `?`
// or `%` in the data directory names that directory and not a fragment, query or escape.
func dsn(path string, q url.Values) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // a Windows drive path
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String()
}
