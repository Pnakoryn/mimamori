// SPDX-License-Identifier: GPL-3.0-or-later

package relations

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// DefaultURL is where the upstream file is fetched from.
const DefaultURL = "https://raw.githubusercontent.com/erengy/anime-relations/master/anime-relations.txt"

const (
	cacheKeyData    = "relations:anime-relations.txt"
	cacheKeyFetched = "relations:fetched_at"
	defaultMaxAge   = 24 * time.Hour
	maxBody         = 4 << 20
)

//go:embed anime-relations.txt
var snapshot []byte

// Embedded parses the embedded snapshot, the offline fallback.
func Embedded() (*Table, error) { return Parse(bytes.NewReader(snapshot)) }

// Cache is the part of store.Store the Manager needs (the kv_cache table).
type Cache interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Manager keeps the current Table: fetched from the network at most once per
// MaxAge, cached in kv_cache, falling back to the last good copy and finally
// to the embedded snapshot.
type Manager struct {
	Cache  Cache
	Client *http.Client
	URL    string
	MaxAge time.Duration
	Now    func() time.Time

	mu    sync.RWMutex
	table *Table
}

// NewManager returns a Manager with default URL, client and refresh interval.
func NewManager(c Cache) *Manager {
	return &Manager{
		Cache:  c,
		Client: &http.Client{Timeout: 30 * time.Second},
		URL:    DefaultURL,
		MaxAge: defaultMaxAge,
		Now:    time.Now,
	}
}

// Table returns the current table, or the embedded snapshot if Load/Refresh
// has not installed one yet.
func (m *Manager) Table() *Table {
	m.mu.RLock()
	t := m.table
	m.mu.RUnlock()
	if t == nil {
		t, _ = Embedded()
	}
	return t
}

// Redirect is Table().Redirect.
func (m *Manager) Redirect(anilistID, episode int) (int, int, bool) {
	return m.Table().Redirect(anilistID, episode)
}

// Into is Table().Into.
func (m *Manager) Into(destID, episode int) []Hop {
	return m.Table().Into(destID, episode)
}

func (m *Manager) set(t *Table) {
	m.mu.Lock()
	m.table = t
	m.mu.Unlock()
}

// Load makes a table available without requiring the network to succeed. It
// uses the cached copy while it is younger than MaxAge, otherwise it tries to
// refresh; if that fails the stale cached copy (or the embedded snapshot) is
// used. The returned error is the refresh failure, if any; a usable table is
// installed regardless.
func (m *Manager) Load(ctx context.Context) error {
	cached, fetchedAt := m.readCache(ctx)
	if cached != nil && m.now().Sub(fetchedAt) < m.MaxAge {
		m.set(cached)
		return nil
	}
	err := m.Refresh(ctx)
	if err == nil {
		return nil
	}
	if cached != nil {
		m.set(cached)
	} else if emb, eerr := Embedded(); eerr == nil {
		m.set(emb)
	}
	return err
}

// Refresh downloads the file, validates it and, on success, caches it and
// installs it. On any failure the current table and cached copy are kept.
func (m *Manager) Refresh(ctx context.Context) error {
	body, err := m.fetch(ctx)
	if err != nil {
		return err
	}
	t, err := Parse(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("relations: parse fetched file: %w", err)
	}
	if t.Len() == 0 {
		return errors.New("relations: fetched file has no rules")
	}
	if err := m.Cache.CacheSet(ctx, cacheKeyData, body, 0); err != nil {
		return err
	}
	stamp := strconv.FormatInt(m.now().Unix(), 10)
	if err := m.Cache.CacheSet(ctx, cacheKeyFetched, []byte(stamp), 0); err != nil {
		return err
	}
	m.set(t)
	return nil
}

func (m *Manager) fetch(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("relations: build request: %w", err)
	}
	resp, err := m.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("relations: fetch: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("relations: fetch: unexpected status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("relations: fetch: %w", err)
	}
	return body, nil
}

// readCache returns the cached table and when it was fetched, or nil.
func (m *Manager) readCache(ctx context.Context) (*Table, time.Time) {
	data, err := m.Cache.CacheGet(ctx, cacheKeyData)
	if err != nil {
		return nil, time.Time{}
	}
	t, err := Parse(bytes.NewReader(data))
	if err != nil || t.Len() == 0 {
		return nil, time.Time{}
	}
	var at time.Time
	if raw, err := m.Cache.CacheGet(ctx, cacheKeyFetched); err == nil {
		if sec, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
			at = time.Unix(sec, 0)
		}
	}
	return t, at
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}
