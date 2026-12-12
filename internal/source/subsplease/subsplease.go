// SPDX-License-Identifier: GPL-3.0-or-later

// Package subsplease is the SubsPlease release source: the group's own RSS feed, the fastest
// way to see a weekly airing episode. The feed is per resolution and carries only the
// newest 50 releases of the group, with the info hash (the guid, base32), the size and the
// date. It has no search, uploader, seeders or trusted flag, so the planner uses it to poll
// airing shows and leaves backfill to the other sources.
//
// The torrent variant of the feed is used: its links are nyaa.si .torrent URLs, which the
// dispatcher and the download client handle like any nyaa release. The source is as polite
// as the others (one process-wide rate limiter, a real User-Agent, a response cache in
// kv_cache, backoff on 429/5xx, HTML answers reported as source.ErrBlocked). A release
// nyaa already stored keeps its nyaa row (seeders, trusted flag, uploader page).
package subsplease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/version"
)

// Name is the source name stored in releases.
const Name = sourceName

const (
	sourceName        = "subsplease"
	defaultBase       = "https://subsplease.org"
	defaultResolution = "1080"
	maxBody           = 8 << 20
	defaultTTL        = 5 * time.Minute
	defaultRetries    = 3
	defaultBackoff    = 5 * time.Second
	maxBackoff        = 2 * time.Minute
)

// DefaultBase is the site SubsPlease's feed is read from; the default source uses it, and
// tests point it at a fake.
var DefaultBase = defaultBase

// Resolutions are the feeds SubsPlease offers.
var Resolutions = []string{"480", "720", "1080"}

// Store is the part of the store the source needs.
type Store interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
	UpsertRelease(ctx context.Context, rel store.Release, now time.Time) error
	GetRelease(ctx context.Context, infoHash string) (store.Release, error)
}

// Options configure a Client. Zero values pick the defaults.
type Options struct {
	BaseURL     string        // default https://subsplease.org
	Resolution  string        // 480, 720 or 1080 (default)
	MinInterval time.Duration // minimum gap between requests, default 5s
	CacheTTL    time.Duration // default 5m; negative disables caching
	MaxRetries  int           // retries on 429/5xx, default 3; negative disables
	Backoff     time.Duration // first backoff step, default 5s (doubles per retry)
	UserAgent   string
	HTTP        *http.Client
	Store       Store        // optional: without it nothing is cached or persisted
	Clock       source.Clock // default: real time
}

// Client implements source.Source for SubsPlease.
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
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("subsplease: invalid base URL %q", o.BaseURL)
	}
	if o.Resolution == "" {
		o.Resolution = defaultResolution
	}
	if !slices.Contains(Resolutions, o.Resolution) {
		return nil, fmt.Errorf("subsplease: resolution %q is not one of %s", o.Resolution, strings.Join(Resolutions, ", "))
	}
	if o.MinInterval <= 0 {
		o.MinInterval = 5 * time.Second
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
	if o.Clock == nil {
		o.Clock = source.RealClock{}
	}
	return &Client{opts: o, base: base, lim: source.NewLimiter(o.Clock, o.MinInterval)}, nil
}

// Name implements source.Source.
func (c *Client) Name() string { return sourceName }

// feedURL is the torrent variant of the feed of the configured resolution ("t" has no value).
func (c *Client) feedURL() string {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/rss/"
	u.RawQuery = "t&r=" + c.opts.Resolution
	return u.String()
}

// Search implements source.Source. Only the latest feed exists: a query with text is an
// error (the planner checks the capabilities), the other query fields are ignored. The feed
// is cached and its releases are upserted into the releases table when a Store is configured.
func (c *Client) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	if strings.TrimSpace(q.Text) != "" {
		return nil, errors.New("subsplease: only the latest feed is available, not text searches")
	}
	target := c.feedURL()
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
	return "subsplease:rss:" + hex.EncodeToString(sum[:])
}

func (c *Client) cacheGet(ctx context.Context, key string) ([]byte, bool) {
	if c.opts.Store == nil || c.opts.CacheTTL < 0 {
		return nil, false
	}
	b, err := c.opts.Store.CacheGet(ctx, key)
	return b, err == nil
}

// persist stores the releases another source does not know and returns the list with the
// stored copy of that source in place of the SubsPlease one.
func (c *Client) persist(ctx context.Context, rels []source.Release) ([]source.Release, error) {
	if c.opts.Store == nil {
		return rels, nil
	}
	now := c.opts.Clock.Now()
	out := make([]source.Release, 0, len(rels))
	for _, r := range rels {
		old, err := c.opts.Store.GetRelease(ctx, r.InfoHash)
		switch {
		case err == nil && old.Source != sourceName:
			out = append(out, fromStore(old))
			continue
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		sr := store.Release{
			InfoHash: r.InfoHash, Source: r.Source, Title: r.Title, Link: r.Link, ViewURL: r.ViewURL, Size: r.Size,
		}
		if !r.PubDate.IsZero() {
			t := r.PubDate
			sr.PubDate = &t
		}
		if err := c.opts.Store.UpsertRelease(ctx, sr, now); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func fromStore(sr store.Release) source.Release {
	r := source.Release{
		Source: sr.Source, InfoHash: sr.InfoHash, Title: sr.Title, Link: sr.Link, ViewURL: sr.ViewURL,
		Size: sr.Size, Seeders: sr.Seeders, Leechers: sr.Leechers, Trusted: sr.Trusted, Remake: sr.Remake,
	}
	if sr.PubDate != nil {
		r.PubDate = *sr.PubDate
	}
	return r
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
		return nil, 0, 0, fmt.Errorf("subsplease: build request: %w", err)
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9, */*;q=0.1")
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("subsplease: request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("subsplease: read response: %w", err)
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
