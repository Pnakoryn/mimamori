// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// Cached views (docs/DESIGN.md "Cached views"): the computed views behind the pages (the
// series list with its wanted results, the dashboard's lists, the week guide) are kept by the
// store's write generation and the effective settings. A write through the store changes the
// generation, so the next request computes the view again: the owner never sees a view from
// before their own action. viewTTL bounds the age of a view on top of that, for what changes
// without a write: the clock (an episode airs) and another process writing the database.
const viewTTL = 30 * time.Second

type viewEntry struct {
	gen uint64
	cfg uint64
	at  time.Time
	v   any
}

// viewCache holds one entry per view name; its values are shared by every request and must
// not be changed by them.
type viewCache struct {
	mu sync.Mutex
	m  map[string]viewEntry
}

// configHash is a hash of the effective configuration (the config file under the stored
// settings): a view keyed by it is computed again when a setting that may shape it changes.
// ok is false when the configuration cannot be encoded: the view is then not cached.
func (s *Server) configHash(ctx context.Context) (uint64, bool) {
	h := fnv.New64a()
	if err := json.NewEncoder(h).Encode(s.effective(ctx)); err != nil {
		s.log.Debug("view cache: encoding the configuration", "err", err)
		return 0, false
	}
	return h.Sum64(), true
}

// cachedView returns the view called name, computing it with compute when the cache has none
// of this generation and configuration, or one older than viewTTL. The generation is read
// before compute runs: a write while it runs leaves the entry behind the next generation.
func cachedView[T any](ctx context.Context, s *Server, name string, compute func(context.Context) (T, error)) (T, error) {
	gen, now := s.o.Store.Generation(), s.now()
	cfg, ok := s.configHash(ctx)
	if !ok {
		return compute(ctx)
	}
	c := &s.views
	c.mu.Lock()
	e, ok := c.m[name]
	c.mu.Unlock()
	if age := now.Sub(e.at); ok && e.gen == gen && e.cfg == cfg && age >= 0 && age < viewTTL {
		if v, ok := e.v.(T); ok {
			return v, nil
		}
	}
	v, err := compute(ctx)
	if err != nil {
		return v, err
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]viewEntry{}
	}
	c.m[name] = viewEntry{gen: gen, cfg: cfg, at: now, v: v}
	c.mu.Unlock()
	return v, nil
}

// progressTTL is how old the download client's progress may be before a request asks for a
// new one; it is fetched in the background, so no request waits on the client.
const progressTTL = 10 * time.Second

// progressCache is the shared snapshot of the download client's progress by info hash
// (lower case). Requests read it; a stale one is refreshed by one background fetch.
type progressCache struct {
	mu      sync.Mutex
	at      time.Time
	snap    map[string]activeDownload
	running bool
}

// progressOf returns the last progress snapshot of the torrents the client lists, by info
// hash, and starts a fetch in the background when it is older than progressTTL. Before the
// first fetch has answered, and while the client cannot answer, the bars are left out, never
// the page.
func (s *Server) progressOf(ctx context.Context) map[string]activeDownload {
	p := &s.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if age := s.now().Sub(p.at); s.o.Client != nil && !p.running && (p.at.IsZero() || age < 0 || age >= progressTTL) {
		p.running = true
		// Detached: the request that noticed the stale snapshot neither waits for the fetch
		// nor cancels it when it ends.
		ctx := context.WithoutCancel(ctx)
		go func() {
			ctx, cancel := context.WithTimeout(ctx, progressTimeout)
			defer cancel()
			s.refreshProgress(ctx)
		}()
	}
	if p.snap == nil {
		return map[string]activeDownload{}
	}
	return p.snap
}

// refreshProgress asks the download client for its torrents and replaces the snapshot; a
// client that cannot answer leaves an empty one.
func (s *Server) refreshProgress(ctx context.Context) {
	out := map[string]activeDownload{}
	if s.o.Client != nil {
		ts, err := s.o.Client.List(ctx, "")
		if err != nil {
			s.log.Debug("dashboard: listing torrents for progress", "err", err)
		}
		for _, t := range ts {
			out[strings.ToLower(t.Hash)] = progressView(t)
		}
	}
	p := &s.progress
	p.mu.Lock()
	p.snap, p.at, p.running = out, s.now(), false
	p.mu.Unlock()
}

// progressView is a torrent's progress as the bars show it.
func progressView(t client.Torrent) activeDownload {
	a := activeDownload{HasProgress: true, Percent: int(max(0, min(1, t.Progress)) * 100)}
	if t.ETA > 0 {
		a.ETA = durString(t.ETA)
	}
	return a
}
