// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Session is a login session; IDHash is the hash of the cookie value.
type Session struct {
	IDHash    string
	CSRFToken string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// APIToken is a Bearer token for scripts; the token itself is only stored hashed.
type APIToken struct {
	ID         int64
	Name       string
	Scope      Scope // what the token may do (ADR 0005 §3.1)
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// AdminPasswordHash returns the bcrypt hash of the admin password, ErrNotFound if none is set.
func (r *repo) AdminPasswordHash(ctx context.Context) (string, error) {
	var h string
	err := r.r.QueryRowContext(ctx, `SELECT password_hash FROM auth_admin WHERE id = 1`).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: admin password: %w", err)
	}
	return h, nil
}

// SetAdminPasswordHash stores the hash and ends every session.
func (r *repo) SetAdminPasswordHash(ctx context.Context, hash string, now time.Time) error {
	if _, err := r.w.ExecContext(ctx, `INSERT INTO auth_admin (id, password_hash, updated_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
		hash, now.Unix()); err != nil {
		return fmt.Errorf("store: set admin password: %w", err)
	}
	if _, err := r.w.ExecContext(ctx, `DELETE FROM auth_sessions`); err != nil {
		return fmt.Errorf("store: end sessions: %w", err)
	}
	return nil
}

// CreateSession stores a session and drops the expired ones.
func (r *repo) CreateSession(ctx context.Context, s Session) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, s.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("store: purge sessions: %w", err)
	}
	if _, err := r.w.ExecContext(ctx, `INSERT INTO auth_sessions (id_hash, csrf_token, created_at, expires_at)
		VALUES (?, ?, ?, ?)`, s.IDHash, s.CSRFToken, s.CreatedAt.Unix(), s.ExpiresAt.Unix()); err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// GetSession returns the unexpired session with the given id hash, or ErrNotFound.
func (r *repo) GetSession(ctx context.Context, idHash string, now time.Time) (Session, error) {
	var (
		s                Session
		created, expires int64
	)
	err := r.r.QueryRowContext(ctx, `SELECT id_hash, csrf_token, created_at, expires_at FROM auth_sessions
		WHERE id_hash = ? AND expires_at > ?`, idHash, now.Unix()).Scan(&s.IDHash, &s.CSRFToken, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("store: get session: %w", err)
	}
	s.CreatedAt, s.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
	return s, nil
}

// DeleteSession ends a session; a missing one is not an error.
func (r *repo) DeleteSession(ctx context.Context, idHash string) error {
	if _, err := r.w.ExecContext(ctx, `DELETE FROM auth_sessions WHERE id_hash = ?`, idHash); err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	return nil
}

// CreateAPIToken stores a token by the hash of its value, with the scope it may
// do (ADR 0005 §3.1). A name in use is an error.
func (r *repo) CreateAPIToken(ctx context.Context, name, tokenHash string, scope Scope, now time.Time) (int64, error) {
	res, err := r.w.ExecContext(ctx, `INSERT INTO auth_tokens (name, token_hash, scope, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO NOTHING`,
		name, tokenHash, string(scope), now.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: create token %q: %w", name, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, fmt.Errorf("store: create token %q: %w", name, err)
	} else if n == 0 {
		return 0, fmt.Errorf("store: create token %q: %w", name, ErrTokenExists)
	}
	return res.LastInsertId()
}

// ListAPITokens returns the tokens, oldest first.
func (r *repo) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT id, name, scope, created_at, last_used_at FROM auth_tokens ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: list tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []APIToken
	for rows.Next() {
		var (
			t        APIToken
			created  int64
			lastUsed sql.NullInt64
		)
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &created, &lastUsed); err != nil {
			return nil, fmt.Errorf("store: list tokens: %w", err)
		}
		t.CreatedAt = time.Unix(created, 0)
		if lastUsed.Valid {
			u := time.Unix(lastUsed.Int64, 0)
			t.LastUsedAt = &u
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeAPIToken deletes the token with the given name; ErrNotFound if there is none.
func (r *repo) RevokeAPIToken(ctx context.Context, name string) error {
	return r.mustAffect(ctx, `DELETE FROM auth_tokens WHERE name = ?`, name)
}

// APITokenByHash returns the token whose value hashes to tokenHash and records the use.
func (r *repo) APITokenByHash(ctx context.Context, tokenHash string, now time.Time) (APIToken, error) {
	var (
		t       APIToken
		created int64
	)
	err := r.r.QueryRowContext(ctx, `SELECT id, name, scope, created_at FROM auth_tokens WHERE token_hash = ?`, tokenHash).
		Scan(&t.ID, &t.Name, &t.Scope, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	if err != nil {
		return APIToken{}, fmt.Errorf("store: token lookup: %w", err)
	}
	t.CreatedAt = time.Unix(created, 0)
	if _, err := r.w.ExecContext(ctx, `UPDATE auth_tokens SET last_used_at = ? WHERE id = ?`, now.Unix(), t.ID); err != nil {
		return APIToken{}, fmt.Errorf("store: token use: %w", err)
	}
	return t, nil
}

// ErrTokenExists means a token with that name exists; names are unique.
var ErrTokenExists = errors.New("a token with that name exists")

// tokenNameRe is the allowed character set for API token names: letters, digits,
// dot, underscore and hyphen (not as the first character).
var tokenNameRe = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]{0,63}$`)

// ValidTokenName checks a token name: 1 to 64 characters from [A-Z a-z 0-9 . _ -],
// not starting with -. The API endpoint and the CLI both use it.
func ValidTokenName(name string) error {
	if name == "" {
		return errors.New("store: token name: empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("store: token name: %d characters (max 64)", len(name))
	}
	if !tokenNameRe.MatchString(name) {
		return fmt.Errorf("store: token name %q: only A-Z a-z 0-9 . _ - allowed, not starting with -", name)
	}
	return nil
}
