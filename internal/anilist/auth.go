// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// PinRedirect is the redirect URL to register for the pin flow.
const PinRedirect = "https://anilist.co/api/v2/oauth/pin"

// SettingToken is the settings key of the token record, and the name of the token in the
// secret store.
const SettingToken = "anilist.token"

// AuthorizeURL returns the URL the user opens to obtain a token via the
// implicit-grant pin flow.
func AuthorizeURL(clientID string) string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("response_type", "token")
	q.Set("redirect_uri", PinRedirect)
	return "https://anilist.co/api/v2/oauth/authorize?" + q.Encode()
}

// StoredToken is the token and its record. The access token lives in the encrypted secret
// store; the rest (when, until when, whose) is a plain setting.
type StoredToken struct {
	// AccessToken is never written to the settings table.
	AccessToken string    `json:"access_token,omitempty"`
	SavedAt     time.Time `json:"saved_at"`
	// ExpiresAt is when AniList stops accepting the token; nil when unknown.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// UserID and UserName are who the token belonged to when it was saved (web UI); zero when unknown.
	UserID   int    `json:"user_id,omitempty"`
	UserName string `json:"user_name,omitempty"`
}

// Settings is the part of *store.Store used for the token record.
type Settings interface {
	GetSettingJSON(ctx context.Context, key string, v any) error
	SetSettingJSON(ctx context.Context, key string, v any) error
}

// TokenStore keeps the token in the secret store and its record next to it (*secrets.Vault).
type TokenStore interface {
	Settings
	DeleteSetting(ctx context.Context, key string) error
	Get(ctx context.Context, name string) (string, error)
	Set(ctx context.Context, name, value, by string) error
	Clear(ctx context.Context, name, by string) error
}

// SaveToken stores the access token. The expiry is read from the token when it is a JWT,
// which AniList's are. by names who saved it (audit log).
func SaveToken(ctx context.Context, s TokenStore, token, by string) error {
	token = strings.TrimSpace(token)
	st := StoredToken{AccessToken: token, SavedAt: time.Now().UTC()}
	if exp, ok := TokenExpiry(token); ok {
		st.ExpiresAt = &exp
	}
	return SaveStoredToken(ctx, s, st, by)
}

// SaveStoredToken stores a complete token record: the token sealed in the secret store,
// the rest as a setting.
func SaveStoredToken(ctx context.Context, s TokenStore, t StoredToken, by string) error {
	if err := s.Set(ctx, SettingToken, strings.TrimSpace(t.AccessToken), by); err != nil {
		return err
	}
	t.AccessToken = ""
	return s.SetSettingJSON(ctx, SettingToken, t)
}

// SaveTokenRecord updates the record of the stored token (who it belongs to) without
// touching the token.
func SaveTokenRecord(ctx context.Context, s TokenStore, t StoredToken) error {
	t.AccessToken = ""
	return s.SetSettingJSON(ctx, SettingToken, t)
}

// LoadToken returns the stored token and its record; store.ErrNotFound when no token is stored.
func LoadToken(ctx context.Context, s TokenStore) (StoredToken, error) {
	tok, err := s.Get(ctx, SettingToken)
	if err != nil {
		return StoredToken{}, err
	}
	var t StoredToken
	if err := s.GetSettingJSON(ctx, SettingToken, &t); err != nil && !errors.Is(err, store.ErrNotFound) {
		return StoredToken{}, err
	}
	t.AccessToken = tok
	return t, nil
}

// DeleteToken forgets the stored token and its record; store.ErrNotFound when none is stored.
func DeleteToken(ctx context.Context, s TokenStore, by string) error {
	err := s.Clear(ctx, SettingToken, by)
	if derr := s.DeleteSetting(ctx, SettingToken); derr != nil && !errors.Is(derr, store.ErrNotFound) {
		return derr
	}
	return err
}

// TokenExpiry returns the "exp" claim of a JWT access token. The signature is not
// checked: the value is only shown to the user, AniList decides whether the token works.
func TokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(claims.Exp), 0).UTC(), true
}

// TokenSource returns a TokenFunc that prefers configured (the config token or
// token_file contents, already resolved by the config package) and falls back
// to the token in the secret store, read for every request so that a token saved in the
// web UI applies at once. s may be nil.
func TokenSource(configured string, s TokenStore) TokenFunc {
	return func(ctx context.Context) (string, error) {
		if t := strings.TrimSpace(configured); t != "" {
			return t, nil
		}
		if s != nil {
			tok, err := s.Get(ctx, SettingToken)
			switch {
			case err == nil && tok != "":
				return tok, nil
			case err != nil && !errors.Is(err, store.ErrNotFound):
				return "", fmt.Errorf("anilist: stored token: %w", err)
			}
		}
		return "", ErrNoToken
	}
}

// StaticToken returns a TokenFunc that always yields token.
func StaticToken(token string) TokenFunc {
	return func(context.Context) (string, error) { return token, nil }
}
