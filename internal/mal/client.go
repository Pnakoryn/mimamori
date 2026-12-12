// SPDX-License-Identifier: GPL-3.0-or-later

package mal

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
)

const (
	// pageSize is the largest page the list call allows ("The maximum value is 1000").
	pageSize = 1000
	// maxPages bounds a listing, so a service that keeps announcing a next page ends in an error.
	maxPages = 100
	// minInterval is the pause between two requests to the API. MyAnimeList publishes no
	// rate limit (it answers 403 when it detects abuse), and a listing is a handful of
	// requests, so the adapter is gentle.
	minInterval = time.Second
	// maxRetries is how often a rate-limited or failing request is repeated.
	maxRetries = 3
	maxBody    = 32 << 20
)

// ErrForbidden is MyAnimeList's 403: it says "DoS detected etc." and is not retried.
var ErrForbidden = errors.New("myanimelist: the API refused the request (403: rate limited or blocked); try again later")

// Options configure a Client.
type Options struct {
	// URL is the API base, empty for MyAnimeList's.
	URL        string
	HTTPClient *http.Client
	// Token returns the access token to send, refreshed when necessary.
	Token func(ctx context.Context) (string, error)
	Now   func() time.Time
	// Sleep waits for d or until ctx ends; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// TokenURL is the token endpoint that refreshing uses (tests replace it).
	TokenURL string
	// MinInterval is the pause between requests; zero is one second.
	MinInterval time.Duration
}

// Client is the MyAnimeList API v2 as far as the list needs it.
type Client struct {
	base  string
	http  *http.Client
	token func(ctx context.Context) (string, error)
	sleep func(ctx context.Context, d time.Duration) error
	pace  *pacer
}

func newClient(o Options) *Client {
	base := strings.TrimRight(o.URL, "/")
	if base == "" {
		base = APIURL
	}
	hc := o.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	sleep := o.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	iv := o.MinInterval
	if iv == 0 {
		iv = minInterval
	}
	return &Client{base: base, http: hc, token: o.Token, sleep: sleep, pace: pacerFor(base, iv, now)}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// pacer spaces the requests to one endpoint, whoever sends them: the API is limited per
// client, and two instances (accounts) of the adapter share it.
type pacer struct {
	now      func() time.Time
	interval time.Duration

	mu   sync.Mutex
	next time.Time // the earliest start of the next request
}

// reserve returns how long the caller must wait, and books its slot.
func (p *pacer) reserve() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	at := p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.interval)
	return at.Sub(now)
}

// delay holds all requests for d (a Retry-After).
func (p *pacer) delay(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t := p.now().Add(d); t.After(p.next) {
		p.next = t
	}
}

var (
	pacersMu sync.Mutex
	pacers   = map[string]*pacer{}
)

func pacerFor(base string, interval time.Duration, now func() time.Time) *pacer {
	pacersMu.Lock()
	defer pacersMu.Unlock()
	p, ok := pacers[base]
	if !ok {
		p = &pacer{now: now, interval: interval}
		pacers[base] = p
	}
	return p
}

// User is the part of /users/@me that the adapter reads.
type User struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ListStatus is my_list_status of an entry (the API calls it list_status in a user's list).
type ListStatus struct {
	Status             string `json:"status"`
	NumEpisodesWatched int    `json:"num_episodes_watched"`
	IsRewatching       bool   `json:"is_rewatching"`
	UpdatedAt          string `json:"updated_at"`
}

// ListItem is one entry of the user's list.
type ListItem struct {
	Node struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"node"`
	ListStatus ListStatus `json:"list_status"`
}

type listPage struct {
	Data   []ListItem `json:"data"`
	Paging struct {
		Next string `json:"next"`
	} `json:"paging"`
}

// Viewer returns the account of the token.
func (c *Client) Viewer(ctx context.Context) (User, error) {
	var u User
	if err := c.get(ctx, "/users/@me", nil, &u); err != nil {
		return User{}, err
	}
	if u.ID <= 0 || u.Name == "" {
		return User{}, errors.New("myanimelist: the answer has no user")
	}
	return u, nil
}

// FetchList returns every entry of the token's user. It follows the pages by offset and
// fails when any page does. NSFW entries are asked for: without nsfw=true the API leaves
// them out of the list, which would unmonitor their series.
func (c *Client) FetchList(ctx context.Context) ([]ListItem, error) {
	var out []ListItem
	for page, offset := 0, 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("myanimelist: more than %d pages of the list", maxPages)
		}
		q := url.Values{
			"fields": {"list_status"},
			"limit":  {strconv.Itoa(pageSize)},
			"offset": {strconv.Itoa(offset)},
			"nsfw":   {"true"},
		}
		var p listPage
		if err := c.get(ctx, "/users/@me/animelist", q, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Data...)
		if p.Paging.Next == "" {
			return out, nil
		}
		if len(p.Data) == 0 {
			return nil, errors.New("myanimelist: an empty page announces a next page")
		}
		offset += len(p.Data)
	}
}

// UpdateListStatus adds the anime to the token's list or updates its entry: PATCH
// /anime/{id}/my_list_status with a form body. The answer is the entry's list status object,
// decoded into out. A 404 (an anime the API does not know) matches provider.ErrNotFound.
func (c *Client) UpdateListStatus(ctx context.Context, animeID int64, form url.Values, out any) error {
	return c.send(ctx, http.MethodPatch, "/anime/"+strconv.FormatInt(animeID, 10)+"/my_list_status", nil, form, out)
}

// DeleteListStatus removes the anime from the token's list: DELETE /anime/{id}/my_list_status.
// A 404 (no entry) matches provider.ErrNotFound; the caller treats that as success.
func (c *Client) DeleteListStatus(ctx context.Context, animeID int64) error {
	return c.send(ctx, http.MethodDelete, "/anime/"+strconv.FormatInt(animeID, 10)+"/my_list_status", nil, nil, nil)
}

// send runs the retry loop for one authenticated request of the given method: rate limiting
// (429) and server errors (502 to 504) are retried a few times; a 401 is provider.ErrUnauthorized;
// a 404 matches provider.ErrNotFound; any other non-2xx is an error carrying the status and the
// service's message. form, when set, is sent as an application/x-www-form-urlencoded body.
func (c *Client) send(ctx context.Context, method, path string, q, form url.Values, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			if err := c.sleep(ctx, backoff(attempt)); err != nil {
				return fmt.Errorf("myanimelist: %w", err)
			}
		}
		retry, wait, err := c.once(ctx, method, u, form, out)
		if err == nil {
			return nil
		}
		if !retry {
			return err
		}
		if wait > 0 {
			c.pace.delay(wait)
		}
		lastErr = err
	}
	return lastErr
}

// get sends one authenticated GET and decodes the JSON answer into out.
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.send(ctx, http.MethodGet, path, q, nil, out)
}

func backoff(attempt int) time.Duration { return time.Duration(1<<attempt) * time.Second }

// once makes a single request of the given method. retry says whether the failure is worth
// another attempt, and wait is the pause the service asked for.
func (c *Client) once(ctx context.Context, method, u string, form url.Values, out any) (retry bool, wait time.Duration, err error) {
	tok, err := c.token(ctx)
	if err != nil {
		return false, 0, unauthorized(err)
	}
	if err := c.sleep(ctx, c.pace.reserve()); err != nil {
		return false, 0, fmt.Errorf("myanimelist: %w", err)
	}
	// The body is nil for a GET/DELETE; the form bytes for a PATCH.
	var bodyReader io.Reader
	if form != nil {
		bodyReader = bytes.NewReader([]byte(form.Encode()))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bodyReader)
	if err != nil {
		return false, 0, errors.New("myanimelist: the API URL is not valid")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, 0, fmt.Errorf("myanimelist: %w", ctx.Err())
		}
		return true, 0, fmt.Errorf("myanimelist: request failed: %w", scrub(err))
	}
	defer func() { _ = resp.Body.Close() }()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return false, 0, provider.Unauthorized("myanimelist: the access token was rejected" + errorText(body) +
			"; connect the account again in Settings, Lists")
	case resp.StatusCode == http.StatusForbidden:
		return false, 0, ErrForbidden
	case resp.StatusCode == http.StatusTooManyRequests:
		return true, retryAfter(resp.Header), errors.New("myanimelist: rate limited (429)")
	case resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable ||
		resp.StatusCode == http.StatusGatewayTimeout:
		return true, retryAfter(resp.Header), fmt.Errorf("myanimelist: the API answered %d", resp.StatusCode)
	case resp.StatusCode == http.StatusNotFound:
		return false, 0, fmt.Errorf("myanimelist: the API has no such entry (404): %w", provider.ErrNotFound)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return false, 0, fmt.Errorf("myanimelist: the API answered %d%s", resp.StatusCode, errorText(body))
	case rerr != nil:
		return true, 0, fmt.Errorf("myanimelist: reading the answer: %w", rerr)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return false, 0, errors.New("myanimelist: the answer is not the JSON the API v2 sends")
		}
	}
	return false, 0, nil
}

// errorText renders the service's {"error", "message"} as a suffix, or "".
func errorText(body []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) != nil || (e.Error == "" && e.Message == "") {
		return ""
	}
	return " (" + strings.Trim(e.Error+": "+e.Message, ": ") + ")"
}

// retryAfter reads Retry-After in seconds, capped at a minute.
func retryAfter(h http.Header) time.Duration {
	n, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Minute)
}

// scrub drops the URL from a transport error; the request has no secret in it, but the
// message is shown to the user and the query is noise.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
