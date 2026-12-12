// SPDX-License-Identifier: GPL-3.0-or-later

package kitsu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/version"
)

// Production endpoints. The API has no documented rate limit; the adapter keeps a minimum
// gap between requests anyway.
const (
	APIEndpoint   = "https://kitsu.io/api/edge"
	TokenEndpoint = "https://kitsu.io/api/oauth/token" //nolint:gosec // G101: API endpoint URL, not a credential
)

const (
	maxAttempts = 4
	maxBody     = 16 << 20
	// defaultInterval is the minimum gap between two requests to one endpoint.
	defaultInterval = 500 * time.Millisecond
	// defaultPage is the page size of a listing; Kitsu's maximum is 500, but every entry
	// brings its anime and their mappings along.
	defaultPage = 100
)

// ErrUnauthorized means Kitsu rejected the token (or there is none). It matches
// provider.ErrUnauthorized, as the list contract requires.
var ErrUnauthorized = provider.Unauthorized("kitsu: not signed in or the token was rejected; connect the account in Settings, Lists")

// APIError reports a failed request.
type APIError struct {
	Status int
	Detail string
}

func (e *APIError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("kitsu: HTTP %d", e.Status)
	}
	return fmt.Sprintf("kitsu: HTTP %d: %s", e.Status, e.Detail)
}

// TokenFunc returns the access token of a request.
type TokenFunc func(ctx context.Context) (string, error)

// limiter spaces the requests to one endpoint and honours Retry-After. Every instance of
// an endpoint shares one, because Kitsu limits by address.
type limiter struct {
	now func() time.Time
	gap time.Duration

	mu   sync.Mutex
	next time.Time
}

// reserve returns how long to wait before sending and books the slot.
func (l *limiter) reserve() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.gap)
	return at.Sub(now)
}

func (l *limiter) blockFor(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.now().Add(d); t.After(l.next) {
		l.next = t
	}
}

var (
	limitersMu sync.Mutex
	limiters   = map[string]*limiter{}
)

func limiterFor(base string, gap time.Duration, now func() time.Time) *limiter {
	limitersMu.Lock()
	defer limitersMu.Unlock()
	l, ok := limiters[base]
	if !ok {
		l = &limiter{now: now}
		limiters[base] = l
	}
	l.mu.Lock()
	l.gap = gap
	l.mu.Unlock()
	return l
}

// client is the JSON:API wire client of one instance. It is safe for concurrent use.
type client struct {
	base     string
	http     *http.Client
	token    TokenFunc
	lim      *limiter
	sleep    func(ctx context.Context, d time.Duration) error
	pageSize int
}

func newClient(base string, hc *http.Client, token TokenFunc, lim *limiter, sleep func(context.Context, time.Duration) error) *client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if sleep == nil {
		sleep = sleepCtx
	}
	return &client{base: strings.TrimRight(base, "/"), http: hc, token: token, lim: lim, sleep: sleep, pageSize: defaultPage}
}

// send executes the request with method, encodes body as JSON when non-nil, and decodes
// the response into out. A 204 has no body to decode. It honours the rate limit, retries
// 429 for every method and 5xx for GET, PATCH and DELETE (not POST: a POST that failed on
// the server may have created the entry, and a retry would create a second one).
func (c *client) send(ctx context.Context, method, path string, body any, out any) error {
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	u := c.base + path
	var bodyBytes []byte
	if body != nil {
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return errors.New("kitsu: marshal request body: " + err.Error())
		}
	}
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		if err := c.sleep(ctx, c.lim.reserve()); err != nil {
			return err
		}
		var bodyReader io.Reader
		if bodyBytes != nil {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		retryAfter, err := c.once(ctx, method, u, token, bodyReader, out)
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
				retryAfter = 30 * time.Second
			}
			c.lim.blockFor(retryAfter)
		case apiErr.Status >= 500 && method != http.MethodPost:
			if err := c.sleep(ctx, backoff); err != nil {
				return err
			}
			backoff *= 2
		default:
			return err
		}
	}
}

// get requests base+path?query and decodes the JSON:API document into out. It waits for
// the rate limit, honours Retry-After on 429 and retries 5xx with exponential backoff.
func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.send(ctx, http.MethodGet, path+"?"+q.Encode(), nil, out)
}

func (c *client) once(ctx context.Context, method, u, token string, body io.Reader, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, errors.New("kitsu: build request: the API URL is not valid")
	}
	req.Header.Set("Accept", "application/vnd.api+json")
	if body != nil {
		req.Header.Set("Content-Type", "application/vnd.api+json")
	}
	req.Header.Set("User-Agent", "mimamori/"+version.Version)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		// A transport error names the URL, which carries no secret.
		return 0, fmt.Errorf("kitsu: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, fmt.Errorf("kitsu: read response: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return 0, fmt.Errorf("%w (HTTP %d)", ErrUnauthorized, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return parseRetryAfter(resp.Header.Get("Retry-After")), &APIError{Status: resp.StatusCode, Detail: errorDetail(raw)}
	case resp.StatusCode/100 != 2:
		return 0, &APIError{Status: resp.StatusCode, Detail: errorDetail(raw)}
	}
	if resp.StatusCode == http.StatusNoContent {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, errors.New("kitsu: the response is not the expected JSON:API document")
	}
	return 0, nil
}

// errorDetail reads the first error of a JSON:API error document.
func errorDetail(raw []byte) string {
	var d struct {
		Errors []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &d) != nil || len(d.Errors) == 0 {
		return ""
	}
	if e := d.Errors[0]; e.Detail != "" {
		return e.Detail
	}
	return d.Errors[0].Title
}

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

// The JSON:API documents the adapter reads.

type resource struct {
	ID            string                  `json:"id"`
	Type          string                  `json:"type"`
	Attributes    json.RawMessage         `json:"attributes"`
	Relationships map[string]relationship `json:"relationships"`
}

type relationship struct {
	Data json.RawMessage `json:"data"` // an identifier, a list of them, or null
}

type identifier struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

func (r relationship) one() (identifier, bool) {
	var id identifier
	if json.Unmarshal(r.Data, &id) != nil || id.ID == "" {
		return identifier{}, false
	}
	return id, true
}

func (r relationship) many() []identifier {
	var ids []identifier
	_ = json.Unmarshal(r.Data, &ids)
	return ids
}

type document struct {
	Data     []resource `json:"data"`
	Included []resource `json:"included"`
	Links    struct {
		Next string `json:"next"`
	} `json:"links"`
}
