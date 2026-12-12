// SPDX-License-Identifier: GPL-3.0-or-later

// Package anilist is a small AniList GraphQL client with rate limiting,
// retries and OAuth token handling.
package anilist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/version"
)

// Endpoint is the production GraphQL endpoint.
const Endpoint = "https://graphql.anilist.co"

const (
	maxAttempts = 4
	maxBody     = 8 << 20
)

// ErrUnauthorized means AniList rejected the token (invalid or expired). It also matches
// provider.ErrUnauthorized, as the list and metadata contracts require.
var ErrUnauthorized = provider.Unauthorized("anilist: token rejected (invalid or expired); connect the account again under Settings, Lists, AniList")

// ErrNoToken means no token is configured or stored. It matches provider.ErrUnauthorized
// too: a missing credential is a rejected one.
var ErrNoToken = provider.Unauthorized("anilist: no account connected; connect one under Settings, Lists, AniList")

// GraphQLError is an entry of the GraphQL "errors" array.
type GraphQLError struct {
	Message string `json:"message"`
	Status  int    `json:"status"`
}

// APIError reports a failed request.
type APIError struct {
	Status int
	Errors []GraphQLError
	Body   string
}

func (e *APIError) Error() string {
	if len(e.Errors) > 0 {
		msgs := make([]string, len(e.Errors))
		for i, g := range e.Errors {
			msgs[i] = g.Message
		}
		return fmt.Sprintf("anilist: HTTP %d: %s", e.Status, strings.Join(msgs, "; "))
	}
	return fmt.Sprintf("anilist: HTTP %d: %s", e.Status, e.Body)
}

// TokenFunc returns the access token for a request. An empty token sends the
// request unauthenticated.
type TokenFunc func(ctx context.Context) (string, error)

// Options configures a Client. Zero values select production defaults.
type Options struct {
	URL        string
	HTTPClient *http.Client
	Token      TokenFunc
	// Now and Sleep are test hooks.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	// lim lets the adapters of one endpoint share a rate limiter (see limiterFor).
	lim *limiter
}

// Client talks to the AniList GraphQL API. It is safe for concurrent use.
type Client struct {
	url   string
	http  *http.Client
	token TokenFunc
	lim   *limiter
	sleep func(ctx context.Context, d time.Duration) error
}

// New builds a Client.
func New(o Options) *Client {
	c := &Client{url: o.URL, http: o.HTTPClient, token: o.Token, sleep: o.Sleep}
	if c.url == "" {
		c.url = Endpoint
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 30 * time.Second}
	}
	if c.sleep == nil {
		c.sleep = sleepCtx
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	c.lim = o.lim
	if c.lim == nil {
		c.lim = &limiter{now: now}
	}
	return c
}

// RateLimit returns the requests left in the current window as reported by the
// last response; ok is false until a response carried the header.
func (c *Client) RateLimit() (remaining int, ok bool) {
	c.lim.mu.Lock()
	defer c.lim.mu.Unlock()
	return c.lim.remaining, c.lim.known
}

type request struct {
	Query     string `json:"query"`
	Variables any    `json:"variables,omitempty"`
}

type response struct {
	Data   json.RawMessage `json:"data"`
	Errors []GraphQLError  `json:"errors"`
}

// Do runs a GraphQL query and decodes the "data" object into out (if non-nil).
// It waits for the rate limit, honours Retry-After on 429 and retries 5xx
// responses with exponential backoff.
func (c *Client) Do(ctx context.Context, query string, vars, out any) error {
	body, err := json.Marshal(request{Query: query, Variables: vars})
	if err != nil {
		return fmt.Errorf("anilist: encode request: %w", err)
	}
	var token string
	if c.token != nil {
		if token, err = c.token(ctx); err != nil {
			return err
		}
	}
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		if err := c.sleep(ctx, c.lim.wait()); err != nil {
			return err
		}
		retryAfter, err := c.once(ctx, body, token, out)
		if err == nil {
			return nil
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || attempt == maxAttempts {
			return err
		}
		switch {
		case apiErr.Status == http.StatusTooManyRequests:
			if retryAfter <= 0 {
				retryAfter = 60 * time.Second
			}
			c.lim.blockFor(retryAfter)
		case apiErr.Status >= 500:
			if err := c.sleep(ctx, backoff); err != nil {
				return err
			}
			backoff *= 2
		default:
			return err
		}
	}
}

func (c *Client) once(ctx context.Context, body []byte, token string, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("anilist: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mimamori/"+version.Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("anilist: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.lim.observe(resp.Header)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, fmt.Errorf("anilist: read response: %w", err)
	}
	var r response
	_ = json.Unmarshal(raw, &r)

	if resp.StatusCode == http.StatusTooManyRequests {
		return parseRetryAfter(resp.Header.Get("Retry-After")),
			&APIError{Status: resp.StatusCode, Errors: r.Errors, Body: snippet(raw)}
	}
	if resp.StatusCode == http.StatusUnauthorized || isAuthError(r.Errors) {
		return 0, fmt.Errorf("%w (%s)", ErrUnauthorized, firstMessage(r.Errors, resp.Status))
	}
	if resp.StatusCode/100 != 2 || len(r.Errors) > 0 {
		return 0, &APIError{Status: resp.StatusCode, Errors: r.Errors, Body: snippet(raw)}
	}
	if out != nil {
		if err := json.Unmarshal(r.Data, out); err != nil {
			return 0, fmt.Errorf("anilist: decode data: %w", err)
		}
	}
	return 0, nil
}

func isAuthError(errs []GraphQLError) bool {
	for _, e := range errs {
		if e.Status == http.StatusUnauthorized || strings.Contains(strings.ToLower(e.Message), "invalid token") {
			return true
		}
	}
	return false
}

func firstMessage(errs []GraphQLError, fallback string) string {
	if len(errs) > 0 {
		return errs[0].Message
	}
	return fallback
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// parseRetryAfter parses delta-seconds or an HTTP date; 0 if absent or invalid.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
