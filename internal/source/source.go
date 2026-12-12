// SPDX-License-Identifier: GPL-3.0-or-later

// Package source defines the interface release sources (nyaa.si, AnimeTosho, Torznab, ...)
// implement, their capabilities and their registry. sourcetest is the contract suite every
// source must pass; docs/adr/0002-provider-adapters.md explains the model.
package source

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// APIVersion is the version of the Source interface. It changes when a method of Source
// (or the meaning of a Query or Release field) changes incompatibly; additions that adapters
// may ignore (a new optional interface, a new capability) keep it.
const APIVersion = 1

// Query is a search against a release source. Zero values mean "no constraint";
// each source maps the fields to its own parameters.
type Query struct {
	Text     string // free-text search terms
	Category string // source category id, e.g. "1_2" (nyaa: Anime - English-translated)
	Filter   int    // source filter, e.g. nyaa f= (0 none, 1 no remakes, 2 trusted only)
	User     string // restrict to one uploader
	// Season and Episode narrow a text search to one episode, for sources whose indexer
	// understands them (Torznab's tvsearch); zero means unset. They are ignored by the others.
	Season, Episode int
}

// Release is one torrent offered by a source.
type Release struct {
	Source    string // name of the source, e.g. "nyaa"
	InfoHash  string // lower-case hex
	Title     string
	Link      string // .torrent download URL
	ViewURL   string // human-readable page
	Category  string // category id, e.g. "1_2"
	Size      int64  // bytes
	Seeders   int
	Leechers  int
	Downloads int
	Trusted   bool
	Remake    bool
	PubDate   time.Time // zero if the source gave none
}

// Source searches for releases.
//
// The contract (checked by sourcetest):
//   - Name is the instance name, stable, and the Source of the releases it returns (a source
//     that shares the releases table may return a row another source stored first).
//   - Search answers a query with the releases the source has, newest first as the source
//     orders them. No result is an empty slice and a nil error, not an error.
//   - Query fields the source has no capability for are ignored; callers check
//     Capabilities before relying on one. A query the source cannot answer at all (an
//     empty query without LatestFeed) is an error.
//   - A protection or other HTML page instead of the feed is ErrBlocked; an HTTP failure
//     after the source's own retries is a *StatusError; a cancelled ctx ends the call with
//     an error that wraps ctx.Err().
//   - Every release has a title and either a link or a page; with the InfoHash capability a
//     lower-case 40-digit hex info hash, and Size and PubDate when the source has them.
//   - Search is safe for concurrent use and keeps the site's rate limits itself.
//   - Errors and the formatted source never contain a credential.
type Source interface {
	// Name identifies the source in stored releases.
	Name() string
	// Search returns the releases matching q, newest first as the source orders them.
	Search(ctx context.Context, q Query) ([]Release, error)
}

// Capabilities says which Query fields and Release fields a source supports.
type Capabilities struct {
	// TextSearch: Query.Text searches.
	TextSearch bool `json:"text_search"`
	// LatestFeed: a query without Text returns the newest releases (an RSS feed), which is
	// how the planner polls airing shows.
	LatestFeed bool `json:"latest_feed"`
	// Uploader: Query.User restricts the results to one uploader (nyaa's u=).
	Uploader bool `json:"uploader"`
	// Category: Query.Category restricts the results to a category.
	Category bool `json:"category"`
	// Filter: Query.Filter is applied (nyaa's f=: no remakes, trusted only).
	Filter bool `json:"filter"`
	// InfoHash: every release carries its info hash. Sources without it cannot be
	// deduplicated or archived and are not usable by the planner yet.
	InfoHash bool `json:"info_hash"`
	// Seeders: Seeders and Leechers are real numbers (rules can rank and gate on them).
	Seeders bool `json:"seeders"`
	// Trusted: the Trusted and Remake flags mean something.
	Trusted bool `json:"trusted"`
}

// Capable is implemented by every registered source (the contract suite requires it). The
// interface stays optional so that test fakes need not declare capabilities.
type Capable interface {
	Capabilities() Capabilities
}

// CapabilitiesOf returns the source's capabilities, and false when it declares none.
func CapabilitiesOf(s Source) (Capabilities, bool) {
	if c, ok := s.(Capable); ok {
		return c.Capabilities(), true
	}
	return Capabilities{}, false
}

// Registry holds the source adapters.
type Registry = provider.Registry[Source]

// Adapter is a registered source adapter.
type Adapter = provider.Adapter[Source]

// NewRegistry returns an empty source registry.
func NewRegistry() *Registry { return provider.NewRegistry[Source](provider.KindSource, APIVersion) }

// ErrBlocked means the source answered with an anti-bot / DDoS-protection page
// or other HTML instead of the expected feed.
var ErrBlocked = errors.New("source: blocked by protection page")

// StatusError is a non-success HTTP answer that is not worth retrying further.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("source: unexpected HTTP status %d", e.Code) }

// Budgeted is implemented by sources that carry their own share of the planner's query
// budget (Torznab indexers): QueryShare is the most requests the planner sends the source in
// one run, apart from the budget of the primary and fallback sources. Zero or less: the default.
type Budgeted interface {
	QueryShare() int
}

// Download is what a stored link turned into at the time it is added.
type Download struct {
	Torrent []byte // the .torrent file's content, or
	Magnet  string // a magnet link the link redirected to
}

// LinkResolver is implemented by sources whose release links cannot carry the credential
// they need (a Prowlarr download proxy wants the API key): the stored link has the credential
// removed, and ResolveLink fetches the torrent with it when the release is added. ok is
// false when the link is not one of the source's.
type LinkResolver interface {
	ResolveLink(ctx context.Context, link string) (d Download, ok bool, err error)
}

var (
	resolversMu sync.RWMutex
	resolvers   = map[string]LinkResolver{}
)

// RegisterLinkResolver makes the source's links resolvable by ResolveLink under its name; a
// later call replaces the earlier one. The pipeline calls it for every source it builds that
// implements LinkResolver.
func RegisterLinkResolver(s Source) {
	r, ok := s.(LinkResolver)
	if !ok {
		return
	}
	resolversMu.Lock()
	resolvers[s.Name()] = r
	resolversMu.Unlock()
}

// ResolveLink resolves a stored link of the named source; ok is false when the source has no
// resolver or the link is not its own.
func ResolveLink(ctx context.Context, sourceName, link string) (d Download, ok bool, err error) {
	resolversMu.RLock()
	r := resolvers[sourceName]
	resolversMu.RUnlock()
	if r == nil || link == "" {
		return Download{}, false, nil
	}
	return r.ResolveLink(ctx, link)
}
