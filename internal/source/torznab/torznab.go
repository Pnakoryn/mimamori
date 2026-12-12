// SPDX-License-Identifier: GPL-3.0-or-later

// Package torznab is the generic Torznab release source: one instance per Torznab endpoint,
// which is how Prowlarr and Jackett expose the indexers the user configured there (public
// sites, and private trackers with the user's own account). Torznab is a Newznab-style API
// over HTTP: `t=caps` says what an indexer can do, `t=search` and `t=tvsearch` answer with
// an RSS feed whose items carry `torznab:attr` elements (seeders, peers, size, infohash,
// magneturl).
//
// The adapter discovers the capabilities on first use and on Check, and falls back to
// conservative defaults when the indexer does not answer. Every instance has its own rate
// limiter and its own share of the planner's query budget (query_share). The API key is a
// declared credential read per request. It is sent as the apikey parameter, as the protocol
// wants, and never shows up in an error, a log line or a stored release: links keep the
// stripped form, and ResolveLink restores the key when the torrent is added (the download
// links of Prowlarr and Jackett are proxies that want it).
package torznab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/version"
)

const (
	maxBody        = 16 << 20
	maxTorrent     = 8 << 20
	defaultRetries = 2
	defaultBackoff = 3 * time.Second
	maxBackoff     = time.Minute
	defaultLimit   = 100
	defaultShare   = 10
	capsTTL        = 6 * time.Hour
	capsRetryAfter = time.Minute
	maxRedirects   = 5
	// defaultCategory is TV/Anime, the Torznab standard category.
	defaultCategory = "5070"
)

// Store is the part of the store the source needs.
type Store interface {
	UpsertRelease(ctx context.Context, rel store.Release, now time.Time) error
	GetRelease(ctx context.Context, infoHash string) (store.Release, error)
}

// Options configure a Client. Zero values pick the defaults.
type Options struct {
	// Name is the instance name: what Name() returns and every Release.Source holds.
	Name string
	// URL is the Torznab endpoint of one indexer (or the aggregate), as Prowlarr and Jackett
	// show it, with or without the trailing /api.
	URL string
	// APIKey returns the current API key; it is called for every request.
	APIKey func(ctx context.Context) (string, error)
	// Categories restrict searches (default: the anime categories the indexer reports, else
	// 5070 TV/Anime).
	Categories []int
	// Limit is the number of results asked for per request (default 100).
	Limit int
	// QueryShare is the planner's per-run cap on requests to this instance (default 10).
	QueryShare  int
	MinInterval time.Duration // minimum gap between requests, default 2s
	MaxRetries  int           // retries on 429/5xx, default 2; negative disables
	Backoff     time.Duration // first backoff step, default 3s (doubles per retry)
	UserAgent   string
	HTTP        *http.Client
	Store       Store        // optional: without it nothing is persisted
	Log         *slog.Logger // optional
	Clock       source.Clock // default: real time
}

// Client implements source.Source, provider.Checker, source.Budgeted and source.LinkResolver
// for one Torznab endpoint.
type Client struct {
	opts Options
	base *url.URL // the endpoint, ending in /api
	lim  *source.Limiter
	log  *slog.Logger

	discMu sync.Mutex // one capabilities discovery at a time
	mu     sync.Mutex
	caps   *Caps
	capsAt time.Time // when caps were discovered
	failAt time.Time // when the last discovery failed
}

var (
	_ source.Source       = (*Client)(nil)
	_ source.Capable      = (*Client)(nil)
	_ source.Budgeted     = (*Client)(nil)
	_ source.LinkResolver = (*Client)(nil)
	_ provider.Checker    = (*Client)(nil)
)

// New builds a Client; nothing is contacted.
func New(o Options) (*Client, error) {
	if !provider.ValidName(o.Name) {
		return nil, fmt.Errorf("torznab: instance name %q is not valid", o.Name)
	}
	if o.URL == "" {
		return nil, errors.New("torznab: url is not set (the Torznab feed URL of the indexer in Prowlarr or Jackett)")
	}
	base, err := url.Parse(strings.TrimSpace(o.URL))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, errors.New("torznab: url must be an http(s) URL")
	}
	if base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("torznab: url must not contain credentials or a query; the API key is a separate credential")
	}
	base.Path = strings.TrimRight(base.Path, "/")
	if !strings.HasSuffix(base.Path, "/api") {
		base.Path += "/api"
	}
	if o.Limit <= 0 {
		o.Limit = defaultLimit
	}
	if o.QueryShare <= 0 {
		o.QueryShare = defaultShare
	}
	if o.MinInterval <= 0 {
		o.MinInterval = 2 * time.Second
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
		o.HTTP = &http.Client{Timeout: 45 * time.Second}
	}
	if o.Clock == nil {
		o.Clock = source.RealClock{}
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Client{opts: o, base: base, lim: source.NewLimiter(o.Clock, o.MinInterval), log: log.With("source", o.Name)}, nil
}

// Name implements source.Source.
func (c *Client) Name() string { return c.opts.Name }

// QueryShare implements source.Budgeted.
func (c *Client) QueryShare() int { return c.opts.QueryShare }

// String names the source without anything secret.
func (c *Client) String() string { return "torznab " + c.opts.Name + " (" + c.endpoint() + ")" }

// GoString is String too, so %#v cannot print more.
func (c *Client) GoString() string { return c.String() }

// endpoint is the configured URL as shown in messages.
func (c *Client) endpoint() string { return c.base.Scheme + "://" + c.base.Host + c.base.Path }

// Capabilities implements source.Capable. It never contacts the indexer: before the
// capabilities are discovered it is the conservative set every Torznab indexer offers, and
// afterwards it follows what `t=caps` said.
func (c *Client) Capabilities() source.Capabilities {
	caps := source.Capabilities{TextSearch: true, LatestFeed: true, Category: true, InfoHash: true, Seeders: true}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps != nil && !c.caps.Text {
		caps.TextSearch = false
	}
	return caps
}

// Discovered returns what `t=caps` said, and false while it has not been asked (or failed).
func (c *Client) Discovered() (Caps, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		return Caps{}, false
	}
	return *c.caps, true
}

// Check implements provider.Checker: it discovers the capabilities (t=caps) and asks for one
// release with the API key, which is what proves the key (Jackett answers caps without it).
func (c *Client) Check(ctx context.Context) error {
	caps, err := c.discover(ctx, true)
	if err != nil {
		return err
	}
	if !caps.Text && !caps.TVSearch {
		c.log.Warn("indexer reports no search; only its latest feed can be used")
	}
	params := url.Values{"t": {"search"}, "limit": {"1"}, "cat": {c.categories(caps, "")}}
	if _, _, err := c.get(ctx, params); err != nil {
		return err
	}
	return nil
}

// categories is the cat parameter: the query's numeric categories, else the configured
// ones, else the indexer's anime categories, else 5070.
func (c *Client) categories(caps Caps, query string) string {
	if q := strings.TrimSpace(query); q != "" && numericList(q) {
		return q
	}
	ids := c.opts.Categories
	if len(ids) == 0 {
		ids = caps.Anime
	}
	if len(ids) == 0 {
		return defaultCategory
	}
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ",")
}

func numericList(s string) bool {
	for _, p := range strings.Split(s, ",") {
		if _, err := strconv.Atoi(strings.TrimSpace(p)); err != nil {
			return false
		}
	}
	return true
}

// discover asks the indexer for its capabilities, unless they are known and fresh (force
// asks again). A failure is returned, but Search carries on with the defaults: a missing
// caps document must not stop searches. After a failure the next attempt waits a minute.
func (c *Client) discover(ctx context.Context, force bool) (Caps, error) {
	c.discMu.Lock()
	defer c.discMu.Unlock()
	now := c.opts.Clock.Now()
	c.mu.Lock()
	switch {
	case !force && c.caps != nil && now.Sub(c.capsAt) < capsTTL:
		defer c.mu.Unlock()
		return *c.caps, nil
	case !force && !c.failAt.IsZero() && now.Sub(c.failAt) < capsRetryAfter:
		defer c.mu.Unlock()
		if c.caps != nil {
			return *c.caps, nil
		}
		return Caps{}, nil
	}
	c.mu.Unlock()
	body, key, err := c.get(ctx, url.Values{"t": {"caps"}})
	var caps Caps
	if err == nil {
		caps, err = parseCaps(c.opts.Name, body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failAt = now
		if c.caps != nil {
			return *c.caps, err
		}
		return Caps{}, redactErr(err, key)
	}
	c.caps, c.capsAt, c.failAt = &caps, now, time.Time{}
	c.log.Debug("capabilities", "server", caps.Server, "text", caps.Text, "tvsearch", caps.TVSearch,
		"season", caps.Season, "episode", caps.Episode, "anime_categories", caps.Anime)
	return caps, nil
}

// Search implements source.Source: an empty query is the indexer's latest feed (t=search
// without q). Query.Category is used when it is a list of Torznab category ids; nyaa-style
// ids and the other query fields are ignored. Season and Episode switch to t=tvsearch when
// the indexer supports it.
func (c *Client) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("torznab %s: %w", c.opts.Name, err)
	}
	caps, derr := c.discover(ctx, false)
	if errors.Is(derr, provider.ErrUnauthorized) {
		return nil, derr
	}
	text := strings.TrimSpace(q.Text)
	if text != "" {
		if d, known := c.Discovered(); known && !d.Text && !d.TVSearch {
			return nil, fmt.Errorf("torznab %s: the indexer does not support text search", c.opts.Name)
		}
	}
	params := url.Values{"t": {"search"}, "extended": {"1"}, "limit": {strconv.Itoa(c.limit(caps))},
		"cat": {c.categories(caps, q.Category)}}
	if text != "" {
		params.Set("q", text)
	}
	if text != "" && (q.Season > 0 || q.Episode > 0) && caps.TVSearch {
		params.Set("t", "tvsearch")
		if q.Season > 0 && caps.Season {
			params.Set("season", strconv.Itoa(q.Season))
		}
		if q.Episode > 0 && caps.Episode {
			params.Set("ep", strconv.Itoa(q.Episode))
		}
	}
	body, key, err := c.get(ctx, params)
	if err != nil {
		return nil, err
	}
	rels, err := parseFeed(c.opts.Name, body, key)
	if err != nil {
		return nil, err
	}
	return c.persist(ctx, rels)
}

func (c *Client) limit(caps Caps) int {
	if caps.Max > 0 {
		return min(c.opts.Limit, caps.Max)
	}
	return c.opts.Limit
}

// persist stores the releases another source does not know and returns the stored copy of
// that source in place of this one's.
func (c *Client) persist(ctx context.Context, rels []source.Release) ([]source.Release, error) {
	if c.opts.Store == nil {
		return rels, nil
	}
	now := c.opts.Clock.Now()
	out := make([]source.Release, 0, len(rels))
	for _, r := range rels {
		old, err := c.opts.Store.GetRelease(ctx, r.InfoHash)
		switch {
		case err == nil && old.Source != c.opts.Name:
			out = append(out, fromStore(old))
			continue
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		sr := store.Release{
			InfoHash: r.InfoHash, Source: r.Source, Title: r.Title, Link: r.Link, ViewURL: r.ViewURL, Size: r.Size,
			Seeders: r.Seeders, Leechers: r.Leechers,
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

// apiKey reads the key for one request.
func (c *Client) apiKey(ctx context.Context) (string, error) {
	var key string
	if c.opts.APIKey != nil {
		var err error
		if key, err = c.opts.APIKey(ctx); err != nil {
			return "", fmt.Errorf("torznab %s: read the API key: %w", c.opts.Name, err)
		}
	}
	if strings.TrimSpace(key) == "" {
		return "", provider.Unauthorized("torznab " + c.opts.Name + ": the API key is not set")
	}
	return strings.TrimSpace(key), nil
}

// get performs a rate-limited request with the API key added and returns the body and the key
// (for redacting later errors). Errors never contain the key.
func (c *Client) get(ctx context.Context, params url.Values) (body []byte, key string, err error) {
	if key, err = c.apiKey(ctx); err != nil {
		return nil, "", err
	}
	u := *c.base
	p := url.Values{}
	for k, v := range params {
		p[k] = v
	}
	p.Set("apikey", key)
	u.RawQuery = p.Encode()
	body, err = c.fetch(ctx, u.String(), key)
	if err != nil {
		return nil, key, redactErr(err, key)
	}
	if aerr := answerError(c.opts.Name, body, func(s string) string { return redactValue(s, key) }); aerr != nil {
		return nil, key, aerr
	}
	c.log.Debug("request", "t", params.Get("t"), "q", params.Get("q"), "url", stripKey(u.String(), key))
	return body, key, nil
}

// fetch performs the GET with backoff on 429/5xx.
func (c *Client) fetch(ctx context.Context, target, key string) ([]byte, error) {
	backoff := c.opts.Backoff
	for attempt := 0; ; attempt++ {
		if err := c.lim.Wait(ctx); err != nil {
			return nil, fmt.Errorf("torznab %s: %w", c.opts.Name, err)
		}
		body, status, retryAfter, err := c.do(ctx, target)
		if err != nil {
			return nil, err
		}
		switch {
		case source.LooksLikeHTML(body):
			return nil, source.ErrBlocked
		case status == http.StatusOK:
			return body, nil
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			if aerr := answerError(c.opts.Name, body, func(s string) string { return redactValue(s, key) }); aerr != nil {
				return nil, aerr
			}
			return nil, provider.Unauthorized(fmt.Sprintf("torznab %s: the indexer rejected the API key (HTTP %d)", c.opts.Name, status))
		case status == http.StatusTooManyRequests || status >= 500:
			if attempt >= c.opts.MaxRetries {
				return nil, &source.StatusError{Code: status}
			}
			c.lim.Delay(min(max(backoff, retryAfter), maxBackoff))
			backoff *= 2
		default:
			if aerr := answerError(c.opts.Name, body, func(s string) string { return redactValue(s, key) }); aerr != nil {
				return nil, aerr
			}
			return nil, &source.StatusError{Code: status}
		}
	}
}

func (c *Client) do(ctx context.Context, target string) (body []byte, status int, retryAfter time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, 0, errors.New("torznab " + c.opts.Name + ": build request") // not wrapped: the URL holds the key
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9, */*;q=0.1")
	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("torznab %s: request: %w", c.opts.Name, cleanErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("torznab %s: read response: %w", c.opts.Name, cleanErr(err))
	}
	return body, resp.StatusCode, source.ParseRetryAfter(resp.Header.Get("Retry-After"), c.opts.Clock.Now()), nil
}

// cleanErr drops the URL (and so the API key) net/http puts into its errors.
func cleanErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// redactErr is the error with the key's value removed from its text, keeping the chain.
func redactErr(err error, key string) error {
	if err == nil || key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return &redacted{msg: redactValue(err.Error(), key), err: err}
}

type redacted struct {
	msg string
	err error
}

func (e *redacted) Error() string { return e.msg }
func (e *redacted) Unwrap() error { return e.err }

// ResolveLink implements source.LinkResolver. A stored http(s) link is a download proxy of
// this Prowlarr or Jackett: it is fetched from the configured endpoint's host (the host
// inside the link may be another name for the same server) with the API key added, and the
// answer is the torrent file, or the magnet link the proxy redirects to. The key goes to the
// configured host only. Magnet links are not resolved (ok is false).
func (c *Client) ResolveLink(ctx context.Context, link string) (source.Download, bool, error) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return source.Download{}, false, nil //nolint:nilerr // a link that does not parse is not one of ours
	}
	key, err := c.apiKey(ctx)
	if err != nil {
		return source.Download{}, true, err
	}
	t := *c.base
	t.Path, t.RawPath, t.Fragment = u.Path, u.RawPath, ""
	q := u.Query()
	keyName := "apikey"
	if strings.Contains(u.Path, "/dl/") {
		keyName = "jackett_apikey"
	}
	q.Set(keyName, key)
	t.RawQuery = q.Encode()
	target := t.String()
	for hop := 0; hop <= maxRedirects; hop++ {
		if err := c.lim.Wait(ctx); err != nil {
			return source.Download{}, true, fmt.Errorf("torznab %s: %w", c.opts.Name, err)
		}
		d, next, err := c.download(ctx, target)
		if err != nil {
			return source.Download{}, true, redactErr(err, key)
		}
		if next == "" {
			return d, true, nil
		}
		if strings.HasPrefix(strings.ToLower(next), "magnet:") {
			return source.Download{Magnet: next}, true, nil
		}
		ref, err := url.Parse(next)
		if err != nil {
			return source.Download{}, true, fmt.Errorf("torznab %s: bad redirect", c.opts.Name)
		}
		next2 := t.ResolveReference(ref)
		if !isHTTP(next2.String()) {
			return source.Download{}, true, fmt.Errorf("torznab %s: bad redirect", c.opts.Name)
		}
		if next2.Host == t.Host { // still the Prowlarr or Jackett server: it wants the key; the tracker must not get it
			nq := next2.Query()
			nq.Set(keyName, key)
			next2.RawQuery = nq.Encode()
		}
		target = next2.String()
	}
	return source.Download{}, true, fmt.Errorf("torznab %s: too many redirects", c.opts.Name)
}

// download performs one GET of a torrent without following redirects: it returns the file,
// or the redirect's target.
func (c *Client) download(ctx context.Context, target string) (source.Download, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return source.Download{}, "", errors.New("torznab " + c.opts.Name + ": build request")
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	hc := *c.opts.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return source.Download{}, "", fmt.Errorf("torznab %s: download: %w", c.opts.Name, cleanErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		loc := resp.Header.Get("Location")
		if loc == "" {
			return source.Download{}, "", &source.StatusError{Code: resp.StatusCode}
		}
		return source.Download{}, loc, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return source.Download{}, "", provider.Unauthorized(fmt.Sprintf("torznab %s: the indexer rejected the API key (HTTP %d)", c.opts.Name, resp.StatusCode))
	case resp.StatusCode != http.StatusOK:
		return source.Download{}, "", &source.StatusError{Code: resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrent+1))
	if err != nil {
		return source.Download{}, "", fmt.Errorf("torznab %s: read torrent: %w", c.opts.Name, cleanErr(err))
	}
	switch {
	case len(b) > maxTorrent:
		return source.Download{}, "", fmt.Errorf("torznab %s: torrent file over %d bytes", c.opts.Name, maxTorrent)
	case source.LooksLikeHTML(b):
		return source.Download{}, "", source.ErrBlocked
	case len(b) == 0 || b[0] != 'd': // a bencoded dictionary
		return source.Download{}, "", fmt.Errorf("torznab %s: the download is not a torrent file", c.opts.Name)
	}
	return source.Download{Torrent: b}, "", nil
}
