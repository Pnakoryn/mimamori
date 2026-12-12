// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// GetSettingJSON decodes the JSON value stored under key into v.
// It returns ErrNotFound if the key is unset.
func (r *repo) GetSettingJSON(ctx context.Context, key string, v any) error {
	var raw string
	err := r.r.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: get setting %q: %w", key, err)
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("store: decode setting %q: %w", key, err)
	}
	return nil
}

// SetSettingJSON stores v, JSON-encoded, under key (insert or replace).
func (r *repo) SetSettingJSON(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("store: encode setting %q: %w", key, err)
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
		key, string(b), time.Now().Unix()); err != nil {
		return fmt.Errorf("store: set setting %q: %w", key, err)
	}
	return nil
}

// ListSettings returns the raw JSON values of the given keys that are stored.
func (r *repo) ListSettings(ctx context.Context, keys []string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if len(keys) == 0 {
		return out, nil
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return nil, fmt.Errorf("store: list settings: %w", err)
	}
	rows, err := r.r.QueryContext(ctx, `SELECT key, value_json FROM settings WHERE key IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return nil, fmt.Errorf("store: list settings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("store: list settings: %w", err)
		}
		out[k] = json.RawMessage(v)
	}
	return out, rows.Err()
}

// DeleteSetting removes a setting; ErrNotFound if it was not set.
func (r *repo) DeleteSetting(ctx context.Context, key string) error {
	return r.mustAffect(ctx, `DELETE FROM settings WHERE key = ?`, key)
}

// CacheGet returns the cached value for key. Expired entries count as
// ErrNotFound (they are removed by CachePurge).
func (r *repo) CacheGet(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	err := r.r.QueryRowContext(ctx, `SELECT value FROM kv_cache
		WHERE key = ? AND (expires_at IS NULL OR expires_at > ?)`, key, time.Now().Unix()).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: cache get %q: %w", key, err)
	}
	return v, nil
}

// CacheSet stores value under key. A ttl <= 0 means the entry never expires.
func (r *repo) CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	var exp any
	if ttl > 0 {
		exp = time.Now().Add(ttl).Unix()
	}
	if value == nil {
		value = []byte{}
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO kv_cache (key, value, expires_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
		key, value, exp); err != nil {
		return fmt.Errorf("store: cache set %q: %w", key, err)
	}
	return nil
}

// CachePurge deletes expired entries and returns how many were removed.
func (r *repo) CachePurge(ctx context.Context) (int64, error) {
	res, err := r.w.ExecContext(ctx, `DELETE FROM kv_cache WHERE expires_at IS NOT NULL AND expires_at <= ?`,
		time.Now().Unix())
	if err != nil {
		return 0, fmt.Errorf("store: cache purge: %w", err)
	}
	return res.RowsAffected()
}
