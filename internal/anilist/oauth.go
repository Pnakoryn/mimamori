// SPDX-License-Identifier: GPL-3.0-or-later

package anilist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Production OAuth endpoints.
const (
	AuthorizeEndpoint = "https://anilist.co/api/v2/oauth/authorize"
	TokenEndpoint     = "https://anilist.co/api/v2/oauth/token" //nolint:gosec // G101: OAuth endpoint URLs, not credentials
)

// CallbackPath is the path of this service that AniList redirects to in the
// authorization-code flow; the redirect URL registered with the API client is base_url + CallbackPath.
const CallbackPath = "/auth/anilist/callback"

// AuthorizeCodeURL returns the URL the user opens to authorize the app in the
// authorization-code flow; AniList redirects to redirectURI with code and state.
func AuthorizeCodeURL(clientID, redirectURI, state string) string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("state", state)
	return AuthorizeEndpoint + "?" + q.Encode()
}

// OAuth exchanges authorization codes for tokens.
type OAuth struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	// TokenURL defaults to TokenEndpoint (tests override it).
	TokenURL string
	HTTP     *http.Client
}

// Exchange turns the code AniList sent to the callback into an access token and, when
// AniList says so, its expiry.
func (o OAuth) Exchange(ctx context.Context, code string) (token string, expires *time.Time, err error) {
	body, _ := json.Marshal(map[string]string{
		"grant_type": "authorization_code", "client_id": o.ClientID, "client_secret": o.ClientSecret,
		"redirect_uri": o.RedirectURI, "code": code,
	})
	u := o.TokenURL
	if u == "" {
		u = TokenEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("anilist token exchange: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Message     string `json:"message"`
		Hint        string `json:"hint"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode/100 != 2 || out.AccessToken == "" {
		msg := out.Message
		if msg == "" {
			msg = out.Error
		}
		if out.Hint != "" {
			msg += ": " + out.Hint
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return "", nil, errors.New("anilist token exchange failed: " + msg)
	}
	if out.ExpiresIn > 0 {
		t := time.Now().UTC().Add(time.Duration(out.ExpiresIn) * time.Second)
		expires = &t
	} else if t, ok := TokenExpiry(out.AccessToken); ok {
		expires = &t
	}
	return out.AccessToken, expires, nil
}
