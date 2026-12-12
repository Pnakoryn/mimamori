// SPDX-License-Identifier: GPL-3.0-or-later

// Package nyaa is the nyaa.si RSS release source. It is polite by design: one
// process-wide rate limiter, a real User-Agent, a short-lived response cache in
// kv_cache and backoff on 429/5xx. HTML answers (DDoS-protection pages) are
// reported as source.ErrBlocked.
package nyaa

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/version"
)

const (
	sourceName     = "nyaa"
	defaultBase    = "https://nyaa.si"
	maxBody        = 8 << 20
	defaultTTL     = 10 * time.Minute
	defaultRetries = 3
	defaultBackoff = 5 * time.Second
	maxBackoff     = 2 * time.Minute
)

// Store is the part of the store the source needs.
type Store interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
	UpsertRelease(ctx context.Context, rel store.Release, now time.Time) error
}

// Options configure a Client. Zero values pick the defaults.
type Options struct {
	BaseURL     string        // default https://nyaa.si
	MinInterval time.Duration // minimum gap between requests, default 3s
	CacheTTL    time.Duration // default 10m; negative disables caching
	MaxRetries  int           // retries on 429/5xx, default 3; negative disables
	Backoff     time.Duration // first backoff step, default 5s (doubles per retry)
	UserAgent   string
	HTTP        *http.Client
	Store       Store        // optional: without it nothing is cached or persisted
	Clock       source.Clock // default: real time
}

// Client implements source.Source for nyaa.si.
type Client struct {
	opts Options
	base *url.URL
	lim  *source.Limiter
}

var _ source.Source = (*Client)(nil)

// New builds a Client.
func New(o Options) (*Client, error) {
	if o.BaseURL == "" {
		o.BaseURL = defaultBase
	}
	base, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("nyaa: invalid base URL %q", o.BaseURL)
	}
	if o.MinInterval <= 0 {
		o.MinInterval = 3 * time.Second
	}
	if o.CacheTTL == 0 {
		o.CacheTTL = defaultTTL
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = defaultRetries
	}
	if o.Backoff <= 0 {
		o.Backoff = defaultBackoff
	}
	if o.UserAgent == "" {
		o.UserAgent = "mimamori/" + version.Version
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	// Real time: one limiter per host for the whole process, so the runs' client and the
	// doctor's check space their requests together. A test clock gets a private limiter.
	var lim *source.Limiter
	if o.Clock == nil {
		o.Clock = source.RealClock{}
		lim = source.SharedLimiter("nyaa "+base.Host, o.MinInterval)
	} else {
		lim = source.NewLimiter(o.Clock, o.MinInterval)
	}
	return &Client{opts: o, base: base, lim: lim}, nil
}

// Name implements source.Source.
func (c *Client) Name() string { return sourceName }

func (c *Client) searchURL(q source.Query) string {
	cat := q.Category
	if cat == "" {
		cat = "0_0"
	}
	v := url.Values{}
	v.Set("page", "rss")
	v.Set("q", q.Text)
	v.Set("c", cat)
	v.Set("f", strconv.Itoa(q.Filter))
	if q.User != "" {
		v.Set("u", q.User)
	}
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/"
	u.RawQuery = v.Encode()
	return u.String()
}

// Search implements source.Source. Results are cached per query and upserted
// into the releases table when a Store is configured.
func (c *Client) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	target := c.searchURL(q)
	key := cacheKey(target)

	if body, ok := c.cacheGet(ctx, key); ok {
		if rels, err := parseFeed(body); err == nil {
			return c.persist(ctx, rels)
		}
	}
	body, err := c.fetch(ctx, target)
	if err != nil {
		return nil, err
	}
	rels, err := parseFeed(body)
	if err != nil {
		return nil, err
	}
	if c.opts.Store != nil && c.opts.CacheTTL > 0 {
		// A failed cache write only costs a repeat request later.
		_ = c.opts.Store.CacheSet(ctx, key, body, c.opts.CacheTTL)
	}
	return c.persist(ctx, rels)
}

func cacheKey(target string) string {
	sum := sha256.Sum256([]byte(target))
	return "nyaa:rss:" + hex.EncodeToString(sum[:])
}

func (c *Client) cacheGet(ctx context.Context, key string) ([]byte, bool) {
	if c.opts.Store == nil || c.opts.CacheTTL < 0 {
		return nil, false
	}
	b, err := c.opts.Store.CacheGet(ctx, key)
	return b, err == nil
}

func (c *Client) persist(ctx context.Context, rels []source.Release) ([]source.Release, error) {
	if c.opts.Store == nil {
		return rels, nil
	}
	now := c.opts.Clock.Now()
	for _, r := range rels {
		sr := store.Release{
			InfoHash: r.InfoHash, Source: r.Source, Title: r.Title, Link: r.Link, ViewURL: r.ViewURL,
			Size: r.Size, Seeders: r.Seeders, Leechers: r.Leechers, Trusted: r.Trusted, Remake: r.Remake,
		}
		if !r.PubDate.IsZero() {
			t := r.PubDate
			sr.PubDate = &t
		}
		if err := c.opts.Store.UpsertRelease(ctx, sr, now); err != nil {
			return nil, err
		}
	}
	return rels, nil
}

// fetch performs the rate-limited GET with backoff on 429/5xx.
func (c *Client) fetch(ctx context.Context, target string) ([]byte, error) {
	backoff := c.opts.Backoff
	for attempt := 0; ; attempt++ {
		if err := c.lim.Wait(ctx); err != nil {
			return nil, err
		}
		body, status, retryAfter, err := c.get(ctx, target)
		if err != nil {
			return nil, err
		}
		switch {
		case status == http.StatusOK:
			if source.LooksLikeHTML(body) {
				return nil, source.ErrBlocked
			}
			return body, nil
		case isProtectionPage(body):
			return nil, source.ErrBlocked
		case status == http.StatusTooManyRequests || status >= 500:
			if attempt >= c.opts.MaxRetries {
				return nil, &source.StatusError{Code: status}
			}
			c.lim.Delay(min(max(backoff, retryAfter), maxBackoff))
			backoff *= 2
		default:
			return nil, &source.StatusError{Code: status}
		}
	}
}

func (c *Client) get(ctx context.Context, target string) (body []byte, status int, retryAfter time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("nyaa: build request: %w", err)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9, */*;q=0.1")
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("nyaa: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("nyaa: read response: %w", err)
	}
	return body, resp.StatusCode, source.ParseRetryAfter(resp.Header.Get("Retry-After"), c.opts.Clock.Now()), nil
}

// isProtectionPage spots anti-bot challenges served with an error status.
func isProtectionPage(body []byte) bool {
	if !source.LooksLikeHTML(body) {
		return false
	}
	low := bytes.ToLower(body[:min(len(body), 16<<10)])
	for _, m := range []string{"ddos-guard", "ddos guard", "just a moment", "checking your browser", "cf-browser-verification"} {
		if bytes.Contains(low, []byte(m)) {
			return true
		}
	}
	return false
}
