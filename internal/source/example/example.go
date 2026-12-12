// SPDX-License-Identifier: GPL-3.0-or-later

package example

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
)

// maxBody bounds one answer; a site that sends more than this is not sending a feed.
const maxBody = 4 << 20

const userAgent = "mimamori (+https://github.com/example/mimamori)"

var infoHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Options configure a Client. Tests set BaseURL to an httptest server.
type Options struct {
	BaseURL     string
	MinInterval time.Duration // the gap between two requests, process-wide
	HTTP        *http.Client  // nil: a client with a 30 s timeout
}

// Client searches the example site. It is safe for concurrent use.
type Client struct {
	base *url.URL
	opts Options

	lim *source.Limiter // spaces the requests MinInterval apart
}

// New builds a client. It validates the base URL and contacts nothing.
func New(o Options) (*Client, error) {
	u, err := url.Parse(o.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("example: base_url %q is not an absolute URL", o.BaseURL)
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{base: u, opts: o, lim: source.NewLimiter(source.RealClock{}, o.MinInterval)}, nil
}

// Name is the instance name, which is also what the releases table stores.
func (c *Client) Name() string { return Type }

// Search returns the releases matching q.Text, in the order the site gives them. No
// matches is an empty slice and no error. Other query fields are ignored: the capabilities
// say which ones the site understands.
func (c *Client) Search(ctx context.Context, q source.Query) ([]source.Release, error) {
	if q.Text == "" {
		return nil, errors.New("example: the site cannot list its latest releases; a text query is required")
	}
	if err := c.lim.Wait(ctx); err != nil {
		return nil, fmt.Errorf("example: %w", err)
	}

	u := c.base.JoinPath("search")
	u.RawQuery = url.Values{"q": {q.Text}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("example: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.opts.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("example: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("example: reading the answer: %w", err)
	}

	// An anti-bot or error page arrives as HTML, whatever the status. It is not a feed.
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")) {
		return nil, source.ErrBlocked
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &source.StatusError{Code: resp.StatusCode}
	}
	return parseFeed(body)
}

// feed is the site's JSON answer: {"items": [...]}.
type feed struct {
	Items []item `json:"items"`
}

type item struct {
	Title     string    `json:"title"`
	InfoHash  string    `json:"info_hash"`
	Torrent   string    `json:"torrent_url"`
	Page      string    `json:"page_url"`
	Size      int64     `json:"size"`
	Seeders   int       `json:"seeders"`
	Published time.Time `json:"published"`
}

// parseFeed maps the answer onto releases. Items the contract cannot represent (no title,
// no usable info hash) are dropped, and an info hash listed twice is kept once.
func parseFeed(body []byte) ([]source.Release, error) {
	var f feed
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("example: not a feed: %w", err)
	}
	out := make([]source.Release, 0, len(f.Items))
	seen := map[string]bool{}
	for _, it := range f.Items {
		hash := strings.ToLower(it.InfoHash)
		if strings.TrimSpace(it.Title) == "" || !infoHash.MatchString(hash) || seen[hash] {
			continue
		}
		seen[hash] = true
		out = append(out, source.Release{
			Source:   Type,
			InfoHash: hash,
			Title:    it.Title,
			Link:     it.Torrent,
			ViewURL:  it.Page,
			Size:     it.Size,
			Seeders:  it.Seeders,
			PubDate:  it.Published,
		})
	}
	return out, nil
}
