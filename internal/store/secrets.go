// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SealedSecret is a row of the secret store: the value only ever exists here encrypted
// (internal/secrets seals and opens it).
type SealedSecret struct {
	Name       string
	KeyID      string
	Nonce      []byte
	Ciphertext []byte
	UpdatedAt  time.Time
	UpdatedBy  string
}

// SecretAudit is one change of a secret.
type SecretAudit struct {
	ID     int64
	Name   string
	Action string // "set" or "clear"
	At     time.Time
	By     string
}

// Secret audit actions.
const (
	SecretSet   = "set"
	SecretClear = "clear"
)

// GetSealedSecret returns the sealed secret named name, ErrNotFound if it is not set.
func (r *repo) GetSealedSecret(ctx context.Context, name string) (SealedSecret, error) {
	s := SealedSecret{Name: name}
	var at int64
	err := r.r.QueryRowContext(ctx, `SELECT key_id, nonce, ciphertext, updated_at, updated_by FROM secrets WHERE name = ?`, name).
		Scan(&s.KeyID, &s.Nonce, &s.Ciphertext, &at, &s.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return SealedSecret{}, ErrNotFound
	}
	if err != nil {
		return SealedSecret{}, fmt.Errorf("store: get secret %q: %w", name, err)
	}
	s.UpdatedAt = time.Unix(at, 0).UTC()
	return s, nil
}

// ListSealedSecrets returns every stored secret, ordered by name.
func (r *repo) ListSealedSecrets(ctx context.Context) ([]SealedSecret, error) {
	rows, err := r.r.QueryContext(ctx, `SELECT name, key_id, nonce, ciphertext, updated_at, updated_by FROM secrets ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("store: list secrets: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SealedSecret
	for rows.Next() {
		var (
			s  SealedSecret
			at int64
		)
		if err := rows.Scan(&s.Name, &s.KeyID, &s.Nonce, &s.Ciphertext, &at, &s.UpdatedBy); err != nil {
			return nil, fmt.Errorf("store: list secrets: %w", err)
		}
		s.UpdatedAt = time.Unix(at, 0).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// PutSealedSecret stores s (insert or replace) and records the change in the audit log.
func (r *repo) PutSealedSecret(ctx context.Context, s SealedSecret) error {
	if _, err := r.w.ExecContext(ctx, `INSERT INTO secrets (name, key_id, nonce, ciphertext, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET key_id = excluded.key_id, nonce = excluded.nonce,
			ciphertext = excluded.ciphertext, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		s.Name, s.KeyID, s.Nonce, s.Ciphertext, s.UpdatedAt.Unix(), s.UpdatedBy); err != nil {
		return fmt.Errorf("store: put secret %q: %w", s.Name, err)
	}
	return r.addSecretAudit(ctx, s.Name, SecretSet, s.UpdatedAt, s.UpdatedBy)
}

// DeleteSealedSecret removes a secret and records the change; ErrNotFound if it was not set.
func (r *repo) DeleteSealedSecret(ctx context.Context, name, by string, now time.Time) error {
	if err := r.mustAffect(ctx, `DELETE FROM secrets WHERE name = ?`, name); err != nil {
		return err
	}
	return r.addSecretAudit(ctx, name, SecretClear, now, by)
}

// addSecretAudit records who set or cleared which secret, as a credential.* audit entry.
// The value is never recorded.
func (r *repo) addSecretAudit(ctx context.Context, name, action string, at time.Time, by string) error {
	return r.RecordAudit(ctx, AuditEntry{
		At: at, Actor: by, Via: "", Action: "credential." + action,
		Target: "credential:" + name, Args: []byte("{}"), Result: "ok", Detail: "",
	})
}

// ListSecretAudit returns the latest limit changes, newest first. Only the entries the
// store itself wrote (no via) count: the API's own credential.* rows (via "api") record
// the request, not the change, and would list each change twice.
func (r *repo) ListSecretAudit(ctx context.Context, limit int) ([]SecretAudit, error) {
	entries, err := r.ListAudit(ctx, AuditFilter{ActionPrefix: "credential."})
	if err != nil {
		return nil, err
	}
	var out []SecretAudit
	for _, e := range entries {
		if e.Via != "" || (limit > 0 && len(out) >= limit) {
			continue
		}
		name, _ := strings.CutPrefix(e.Target, "credential:")
		action, _ := strings.CutPrefix(e.Action, "credential.")
		out = append(out, SecretAudit{ID: e.ID, Name: name, Action: action, At: e.At, By: e.Actor})
	}
	return out, nil
}
