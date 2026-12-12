// SPDX-License-Identifier: GPL-3.0-or-later

// Package oauth holds the OAuth 2.0 pieces that the list providers share (MyAnimeList,
// Kitsu, AniList): authorization code with PKCE, the pin/paste flow, the password grant,
// refresh, and a token source that refreshes and persists the token in the secret store.
//
// Nothing here logs or formats a token: Token implements String, GoString and LogValue
// with a redaction, and errors carry the server's error code and description only, never a
// request or response body.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Token is an OAuth token set. It is stored as JSON under the credential's secret name.
type Token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	Scope        string `json:"scope,omitempty"`
	// Expiry is when the access token stops working; zero for a token that does not expire
	// or whose lifetime is unknown (a pasted token).
	Expiry time.Time `json:"expiry,omitzero"`
	// SavedAt is when the token set was obtained.
	SavedAt time.Time `json:"saved_at,omitzero"`
}

const redacted = "oauth.Token{redacted}"

// String redacts the token.
func (Token) String() string { return redacted }

// GoString redacts the token.
func (Token) GoString() string { return redacted }

// LogValue redacts the token in structured logs.
func (Token) LogValue() slog.Value { return slog.StringValue(redacted) }

// Encode returns the JSON form that is kept in the secret store.
func (t Token) Encode() string {
	b, _ := json.Marshal(t) //nolint:gosec // G117: the token is meant to be serialised into the encrypted secret store
	return string(b)
}

// Parse reads a stored value: the JSON of Encode, or a bare access token (a token pasted
// by the user or set with `secrets set`), which then has no expiry or refresh token.
func Parse(s string) (Token, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Token{}, errors.New("oauth: empty token")
	}
	if strings.HasPrefix(s, "{") {
		var t Token
		if err := json.Unmarshal([]byte(s), &t); err != nil {
			return Token{}, errors.New("oauth: the stored token is not valid JSON")
		}
		if t.AccessToken == "" {
			return Token{}, errors.New("oauth: the token has no access_token")
		}
		return t, nil
	}
	return Token{AccessToken: s}, nil
}

// Expires reports whether the token has a known expiry.
func (t Token) Expires() bool { return !t.Expiry.IsZero() }

// Expired reports whether the access token has stopped (or, with skew, is about to stop) working.
func (t Token) Expired(now time.Time, skew time.Duration) bool {
	return t.Expires() && !now.Add(skew).Before(t.Expiry)
}

// Info is what may be shown about a token: never its value.
type Info struct {
	Connected   bool       `json:"connected"`
	Expires     *time.Time `json:"expires,omitempty"`
	Expired     bool       `json:"expired"`
	Refreshable bool       `json:"refreshable"`
	SavedAt     *time.Time `json:"saved_at,omitempty"`
}

// Describe summarises the stored value s as of now. An unreadable value is "not connected".
func Describe(s string, now time.Time) Info {
	t, err := Parse(s)
	if err != nil {
		return Info{}
	}
	in := Info{Connected: true, Refreshable: t.RefreshToken != "", Expired: t.Expired(now, 0)}
	if t.Expires() {
		e := t.Expiry
		in.Expires = &e
	}
	if !t.SavedAt.IsZero() {
		at := t.SavedAt
		in.SavedAt = &at
	}
	return in
}

// Error is an error response of the token endpoint. It never contains a request value.
type Error struct {
	Status      int
	Code        string // the "error" field, e.g. invalid_grant
	Description string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("oauth: the token endpoint answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

// Rejected reports whether the server refused the grant itself (a revoked or expired
// refresh token, a wrong password), so the user must connect again.
func (e *Error) Rejected() bool {
	return e.Code == "invalid_grant" || e.Code == "invalid_client" || e.Code == "unauthorized_client" ||
		e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

// Client talks to one service's OAuth endpoints.
type Client struct {
	ClientID     string
	ClientSecret string // empty for public clients
	AuthURL      string
	TokenURL     string
	// RedirectURL is where the service sends the browser back to (BaseURL + callback path).
	RedirectURL string
	Scopes      []string
	// PKCEPlain selects the "plain" code challenge method instead of S256.
	PKCEPlain bool
	// BasicAuth sends the client credentials as HTTP basic authentication instead of in the body.
	BasicAuth bool
	HTTP      *http.Client
	Now       func() time.Time
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// NewVerifier returns a random PKCE code verifier (RFC 7636, 64 characters).
func NewVerifier() (string, error) {
	b := make([]byte, 48)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewState returns a random state parameter.
func NewState() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Challenge derives the code challenge of a verifier (S256 unless plain).
func Challenge(verifier string, plain bool) string {
	if plain {
		return verifier
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthCodeURL is the address the user opens to grant access. A non-empty verifier turns on
// PKCE.
func (c *Client) AuthCodeURL(state, verifier string) (string, error) {
	u, err := url.Parse(c.AuthURL)
	if err != nil || u.Host == "" {
		return "", errors.New("oauth: the authorization URL is not valid")
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	if c.RedirectURL != "" {
		q.Set("redirect_uri", c.RedirectURL)
	}
	if len(c.Scopes) > 0 {
		q.Set("scope", strings.Join(c.Scopes, " "))
	}
	q.Set("state", state)
	if verifier != "" {
		q.Set("code_challenge", Challenge(verifier, c.PKCEPlain))
		if c.PKCEPlain {
			q.Set("code_challenge_method", "plain")
		} else {
			q.Set("code_challenge_method", "S256")
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange trades an authorization code (and the PKCE verifier, if used) for a token.
func (c *Client) Exchange(ctx context.Context, code, verifier string) (Token, error) {
	v := url.Values{"grant_type": {"authorization_code"}, "code": {code}}
	if c.RedirectURL != "" {
		v.Set("redirect_uri", c.RedirectURL)
	}
	if verifier != "" {
		v.Set("code_verifier", verifier)
	}
	return c.token(ctx, v, "")
}

// Refresh trades a refresh token for a new token set. The old refresh token is kept when
// the answer has none.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	return c.token(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}, refreshToken)
}

// Password exchanges the user's name and password for a token (the password flow, for
// services like Kitsu). The password is sent once and not kept.
func (c *Client) Password(ctx context.Context, username, password string) (Token, error) {
	v := url.Values{"grant_type": {"password"}, "username": {username}, "password": {password}}
	if len(c.Scopes) > 0 {
		v.Set("scope", strings.Join(c.Scopes, " "))
	}
	return c.token(ctx, v, "")
}

type tokenResponse struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	TokenType    string          `json:"token_type"`
	Scope        string          `json:"scope"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	Error        string          `json:"error"`
	Description  string          `json:"error_description"`
}

func (c *Client) token(ctx context.Context, v url.Values, keepRefresh string) (Token, error) {
	if c.TokenURL == "" {
		return Token{}, errors.New("oauth: no token URL")
	}
	if !c.BasicAuth {
		// An empty client id is left out: Kitsu answers a request without one with its public
		// client, and one with an empty id with invalid_client.
		if c.ClientID != "" {
			v.Set("client_id", c.ClientID)
		}
		if c.ClientSecret != "" {
			v.Set("client_secret", c.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURL, strings.NewReader(v.Encode()))
	if err != nil {
		return Token{}, errors.New("oauth: the token URL is not valid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.BasicAuth {
		req.SetBasicAuth(c.ClientID, c.ClientSecret)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		// net/url errors carry the URL, not the body; the URL has no secret.
		return Token{}, fmt.Errorf("oauth: token request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Token{}, fmt.Errorf("oauth: read the token response: %w", err)
	}
	var tr tokenResponse
	jsonErr := json.Unmarshal(body, &tr)
	if resp.StatusCode/100 != 2 || tr.Error != "" {
		e := &Error{Status: resp.StatusCode, Code: tr.Error, Description: tr.Description}
		if jsonErr != nil {
			e.Code, e.Description = "", ""
		}
		return Token{}, e
	}
	if jsonErr != nil || tr.AccessToken == "" {
		return Token{}, errors.New("oauth: the token response has no access token")
	}
	now := c.now().UTC()
	t := Token{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, TokenType: tr.TokenType, Scope: tr.Scope, SavedAt: now}
	if t.RefreshToken == "" {
		t.RefreshToken = keepRefresh
	}
	if secs := expiresIn(tr.ExpiresIn); secs > 0 {
		t.Expiry = now.Add(time.Duration(secs) * time.Second)
	}
	return t, nil
}

// expiresIn reads expires_in, which services send as a number or a string.
func expiresIn(raw json.RawMessage) int64 {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		if i, err := n.Int64(); err == nil {
			return i
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		var i int64
		if _, err := fmt.Sscan(s, &i); err == nil {
			return i
		}
	}
	return 0
}
