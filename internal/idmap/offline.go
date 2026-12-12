// SPDX-License-Identifier: GPL-3.0-or-later

package idmap

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// The offline mapping database is derived from manami-project/anime-offline-database
// (https://github.com/manami-project/anime-offline-database), which is made available
// under the Open Database License v1.0 (ODbL) with its contents under the Database
// Contents License v1.0 (DbCL). Only the cross references between AniList, MyAnimeList,
// Kitsu and AniDB are kept; offline-ids.tsv is that derived database, available under the
// ODbL as well (see offline-ids.LICENSE.md). Fribb/anime-lists, the other candidate, has no
// licence, so it cannot be redistributed.

// DefaultOfflineURL is the latest release of the offline database, one JSON object per line.
const DefaultOfflineURL = "https://github.com/manami-project/anime-offline-database/releases/latest/download/anime-offline-database.jsonl"

const (
	offlineCacheData    = "idmap:offline-ids.tsv"
	offlineCacheFetched = "idmap:offline_fetched_at"
	offlineMaxAge       = 7 * 24 * time.Hour // the upstream file is released weekly
	offlineMaxBody      = 256 << 20          // about 62 MB in 2026
	// minOfflineEntries guards against a truncated or wrong file replacing a good copy.
	minOfflineEntries = 10000
)

//go:embed offline-ids.tsv
var offlineSnapshot []byte

// offlineNamespaces are the namespaces the database maps, in column order.
var offlineNamespaces = []provider.Namespace{provider.NSAniList, provider.NSMAL, provider.NSKitsu, provider.NSAniDB}

// DB is a parsed offline mapping database: entries with their IDs at the list sites. An ID
// that two entries claim is ambiguous and maps nothing. Immutable and safe for concurrent use.
type DB struct {
	// Updated is the upstream file's lastUpdate ("2026-07-04").
	Updated string
	entries []provider.IDs
	index   map[provider.ExternalID]int // -1: ambiguous
}

// Len is the number of entries.
func (db *DB) Len() int {
	if db == nil {
		return 0
	}
	return len(db.entries)
}

// Lookup returns the IDs of the entry with the given ID, that ID included.
func (db *DB) Lookup(id provider.ExternalID) (provider.IDs, bool) {
	if db == nil {
		return nil, false
	}
	i, ok := db.index[id]
	if !ok || i < 0 {
		return nil, false
	}
	return append(provider.IDs(nil), db.entries[i]...), true
}

func newDB(updated string, entries []provider.IDs) *DB {
	db := &DB{Updated: updated, index: map[provider.ExternalID]int{}}
	for _, ids := range entries {
		if len(ids) < 2 {
			continue // maps nothing
		}
		i := len(db.entries)
		db.entries = append(db.entries, ids)
		for _, id := range ids {
			if _, dup := db.index[id]; dup {
				db.index[id] = -1
			} else {
				db.index[id] = i
			}
		}
	}
	return db
}

// ParseTSV reads the compact form (offline-ids.tsv): "#" comment lines ("# updated: DATE"
// gives Updated), then one entry per line with the anilist, mal, kitsu and anidb IDs
// separated by tabs, empty when unknown.
func ParseTSV(r io.Reader) (*DB, error) {
	sc := bufio.NewScanner(r)
	var updated string
	var entries []provider.IDs
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "#"); ok {
			if v, ok := strings.CutPrefix(strings.TrimSpace(rest), "updated:"); ok {
				updated = strings.TrimSpace(v)
			}
			continue
		}
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != len(offlineNamespaces) {
			return nil, fmt.Errorf("idmap: offline database line %d: want %d columns", n, len(offlineNamespaces))
		}
		var ids provider.IDs
		for i, c := range cols {
			if c == "" {
				continue
			}
			if v, err := strconv.Atoi(c); err != nil || v <= 0 {
				return nil, fmt.Errorf("idmap: offline database line %d: bad ID %q", n, c)
			}
			ids = append(ids, provider.ExternalID{Namespace: offlineNamespaces[i], ID: c})
		}
		entries = append(entries, ids)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("idmap: read offline database: %w", err)
	}
	return newDB(updated, entries), nil
}

// WriteTSV writes the compact form ParseTSV reads, with a header naming the source and
// its licence.
func (db *DB) WriteTSV(w io.Writer) error {
	bw := bufio.NewWriter(w)
	_, _ = fmt.Fprintf(bw, "# Cross references of manami-project/anime-offline-database (ODbL 1.0, contents DbCL 1.0).\n")
	_, _ = fmt.Fprintf(bw, "# Derived database, available under the ODbL 1.0: see offline-ids.LICENSE.md.\n")
	_, _ = fmt.Fprintf(bw, "# updated: %s\n", db.Updated)
	_, _ = fmt.Fprintf(bw, "# columns: anilist mal kitsu anidb\n")
	for _, ids := range db.entries {
		cols := make([]string, len(offlineNamespaces))
		for i, ns := range offlineNamespaces {
			cols[i], _ = ids.Get(ns)
		}
		_, _ = fmt.Fprintln(bw, strings.Join(cols, "\t"))
	}
	return bw.Flush() // a bufio.Writer keeps the first write error for Flush
}

// sourceHosts maps the URL prefixes of the offline database's sources to namespaces.
var sourceHosts = []struct {
	prefix string
	ns     provider.Namespace
}{
	{"https://anilist.co/anime/", provider.NSAniList},
	{"https://myanimelist.net/anime/", provider.NSMAL},
	{"https://kitsu.app/anime/", provider.NSKitsu},
	{"https://kitsu.io/anime/", provider.NSKitsu},
	{"https://anidb.net/anime/", provider.NSAniDB},
}

// SourceIDs reads the IDs of an anime-offline-database entry from its source URLs. An entry
// that lists two IDs of one site keeps neither of them.
func SourceIDs(sources []string) provider.IDs {
	count := map[provider.Namespace]int{}
	var ids provider.IDs
	for _, src := range sources {
		for _, h := range sourceHosts {
			rest, ok := strings.CutPrefix(src, h.prefix)
			if !ok {
				continue
			}
			if id, err := strconv.Atoi(rest); err == nil && id > 0 {
				count[h.ns]++
				ids = ids.With(h.ns, rest)
			}
		}
	}
	var keep provider.IDs
	for _, id := range ids {
		if count[id.Namespace] == 1 {
			keep = append(keep, id)
		}
	}
	return keep
}

// ParseManami reads anime-offline-database.jsonl: a header line with the licence and
// lastUpdate, then one anime per line. An entry that lists two IDs of one site keeps
// neither of them.
func ParseManami(r io.Reader) (*DB, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256<<10), 16<<20)
	var updated string
	var entries []provider.IDs
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var v struct {
			Sources    []string `json:"sources"`
			LastUpdate string   `json:"lastUpdate"`
			License    *struct {
				Name string `json:"name"`
			} `json:"license"`
		}
		if err := json.Unmarshal(line, &v); err != nil {
			return nil, fmt.Errorf("idmap: offline database line %d: %w", n, err)
		}
		if n == 1 {
			if v.License == nil || !strings.Contains(v.License.Name, "ODbL") {
				return nil, errors.New("idmap: offline database: the header does not name the ODbL licence")
			}
			updated = v.LastUpdate
			continue
		}
		keep := SourceIDs(v.Sources)
		entries = append(entries, keep)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("idmap: read offline database: %w", err)
	}
	if updated == "" {
		return nil, errors.New("idmap: offline database has no header")
	}
	return newDB(updated, entries), nil
}

// EmbeddedOffline parses the embedded snapshot.
func EmbeddedOffline() (*DB, error) { return ParseTSV(bytes.NewReader(offlineSnapshot)) }

// Cache is the part of store.Store the Offline manager needs (the kv_cache table).
type Cache interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Offline keeps the current offline mapping database: downloaded at most once per MaxAge,
// reduced to its cross references and cached in kv_cache, falling back to the last good
// copy and finally to the embedded snapshot (the same scheme as anime-relations).
type Offline struct {
	Cache  Cache
	Client *http.Client
	// URL is the JSON Lines release; "" disables refreshing (the snapshot or cache is used).
	URL    string
	MaxAge time.Duration
	Now    func() time.Time

	mu sync.RWMutex
	db *DB
}

// NewOffline returns an Offline manager with the default URL and refresh interval.
func NewOffline(c Cache) *Offline {
	return &Offline{Cache: c, Client: &http.Client{Timeout: 5 * time.Minute}, URL: DefaultOfflineURL,
		MaxAge: offlineMaxAge, Now: time.Now}
}

// DB returns the current database, or the embedded snapshot before Load installed one.
func (o *Offline) DB() *DB {
	if o == nil {
		return nil
	}
	o.mu.RLock()
	db := o.db
	o.mu.RUnlock()
	if db == nil {
		db, _ = EmbeddedOffline()
	}
	return db
}

func (o *Offline) set(db *DB) {
	o.mu.Lock()
	o.db = db
	o.mu.Unlock()
}

// Load installs a database without requiring the network: the cached copy while it is
// younger than MaxAge, else a fresh download, else the stale cached copy or the snapshot.
// The error is the refresh failure, if any; a usable database is installed regardless.
func (o *Offline) Load(ctx context.Context) error {
	cached, at := o.readCache(ctx)
	if cached != nil && (o.URL == "" || o.now().Sub(at) < o.MaxAge) {
		o.set(cached)
		return nil
	}
	if o.URL == "" {
		emb, err := EmbeddedOffline()
		if err == nil {
			o.set(emb)
		}
		return err
	}
	err := o.Refresh(ctx)
	if err == nil {
		return nil
	}
	if cached != nil {
		o.set(cached)
	} else if emb, eerr := EmbeddedOffline(); eerr == nil {
		o.set(emb)
	}
	return err
}

// Refresh downloads and parses the database and, when it looks complete, caches its
// compact form and installs it. On failure the current copy stays.
func (o *Offline) Refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.URL, nil)
	if err != nil {
		return fmt.Errorf("idmap: offline database: %w", err)
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return fmt.Errorf("idmap: fetch offline database: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("idmap: fetch offline database: unexpected status %s", resp.Status)
	}
	db, err := ParseManami(io.LimitReader(resp.Body, offlineMaxBody))
	if err != nil {
		return err
	}
	if db.Len() < minOfflineEntries {
		return fmt.Errorf("idmap: fetched offline database has only %d entries", db.Len())
	}
	var buf bytes.Buffer
	if err := db.WriteTSV(&buf); err != nil {
		return err
	}
	if err := o.Cache.CacheSet(ctx, offlineCacheData, buf.Bytes(), 0); err != nil {
		return err
	}
	if err := o.Cache.CacheSet(ctx, offlineCacheFetched, []byte(strconv.FormatInt(o.now().Unix(), 10)), 0); err != nil {
		return err
	}
	o.set(db)
	return nil
}

func (o *Offline) readCache(ctx context.Context) (*DB, time.Time) {
	data, err := o.Cache.CacheGet(ctx, offlineCacheData)
	if err != nil {
		return nil, time.Time{}
	}
	db, err := ParseTSV(bytes.NewReader(data))
	if err != nil || db.Len() == 0 {
		return nil, time.Time{}
	}
	var at time.Time
	if raw, err := o.Cache.CacheGet(ctx, offlineCacheFetched); err == nil {
		if sec, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
			at = time.Unix(sec, 0)
		}
	}
	return db, at
}

func (o *Offline) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}
