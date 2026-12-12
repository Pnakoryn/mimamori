// SPDX-License-Identifier: GPL-3.0-or-later

package idmap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

const manamiHeader = `{"$schema":"x","license":{"name":"Open Data Commons Open Database License (ODbL) v1.0 + Database Contents License (DbCL) v1.0","url":"x"},"repository":"x","lastUpdate":"2026-07-04"}`

func manamiLine(sources ...string) string {
	q := make([]string, len(sources))
	for i, s := range sources {
		q[i] = `"` + s + `"`
	}
	return `{"sources":[` + strings.Join(q, ",") + `],"title":"x","type":"TV","episodes":12}`
}

func TestParseManami(t *testing.T) {
	in := strings.Join([]string{
		manamiHeader,
		manamiLine("https://anidb.net/anime/17617", "https://anilist.co/anime/154587", "https://anime-planet.com/anime/x",
			"https://kitsu.app/anime/46474", "https://myanimelist.net/anime/52991"),
		// Two MAL IDs in one entry: MAL is dropped, the rest stays.
		manamiLine("https://anilist.co/anime/1", "https://myanimelist.net/anime/2", "https://myanimelist.net/anime/3"),
		// The older kitsu.io host.
		manamiLine("https://kitsu.io/anime/7", "https://anilist.co/anime/8"),
		// One site only: maps nothing.
		manamiLine("https://anilist.co/anime/9"),
		// anilist:10 in two entries: ambiguous, maps nothing.
		manamiLine("https://anilist.co/anime/10", "https://myanimelist.net/anime/11"),
		manamiLine("https://anilist.co/anime/10", "https://myanimelist.net/anime/12"),
	}, "\n")
	db, err := ParseManami(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if db.Updated != "2026-07-04" || db.Len() != 4 {
		t.Fatalf("updated %q, %d entries", db.Updated, db.Len())
	}
	got, ok := db.Lookup(ext("mal:52991"))
	if !ok || len(got) != 4 {
		t.Fatalf("lookup mal:52991 = %v", got)
	}
	if v, _ := got.Get(provider.NSAniDB); v != "17617" {
		t.Errorf("anidb = %q", v)
	}
	if got, ok := db.Lookup(ext("anilist:1")); ok {
		t.Errorf("an entry with one site left maps %v", got)
	}
	if _, ok := db.Lookup(ext("mal:2")); ok {
		t.Error("a doubled MAL ID maps")
	}
	if got, _ := db.Lookup(ext("kitsu:7")); len(got) != 2 {
		t.Errorf("kitsu.io: %v", got)
	}
	if _, ok := db.Lookup(ext("anilist:10")); ok {
		t.Error("an ambiguous ID maps")
	}
	if got, ok := db.Lookup(ext("mal:11")); !ok || len(got) != 2 {
		t.Errorf("mal:11 = %v (its entry still maps by its own ID)", got)
	}

	// The compact form keeps everything.
	var buf bytes.Buffer
	if err := db.WriteTSV(&buf); err != nil {
		t.Fatal(err)
	}
	back, err := ParseTSV(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if back.Updated != db.Updated || back.Len() != db.Len() {
		t.Fatalf("round trip: %q %d", back.Updated, back.Len())
	}
	if got, _ := back.Lookup(ext("kitsu:46474")); len(got) != 4 {
		t.Errorf("round trip lookup = %v", got)
	}

	if _, err := ParseManami(strings.NewReader(manamiLine("https://anilist.co/anime/1"))); err == nil {
		t.Error("a file without the licence header was accepted")
	}
	if _, err := ParseTSV(strings.NewReader("1\t2\n")); err == nil {
		t.Error("a short line was accepted")
	}
	if _, err := ParseTSV(strings.NewReader("x\t\t\t\n")); err == nil {
		t.Error("a bad ID was accepted")
	}
}

func TestEmbeddedOffline(t *testing.T) {
	db, err := EmbeddedOffline()
	if err != nil {
		t.Fatal(err)
	}
	if db.Len() < minOfflineEntries || db.Updated == "" {
		t.Fatalf("embedded snapshot: %d entries, updated %q", db.Len(), db.Updated)
	}
	got, ok := db.Lookup(ext("anilist:154587"))
	if !ok {
		t.Fatal("Frieren is not in the snapshot")
	}
	if v, _ := got.Get(provider.NSMAL); v != "52991" {
		t.Errorf("Frieren's MAL ID = %q", v)
	}
}

// memCache is a kv_cache in memory.
type memCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (c *memCache) CacheGet(_ context.Context, key string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	if !ok {
		return nil, errors.New("not found")
	}
	return v, nil
}

func (c *memCache) CacheSet(_ context.Context, key string, value []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string][]byte{}
	}
	c.m[key] = value
	return nil
}

// bigManami is a valid upstream file with n entries; entry i maps anilist:i to mal:i+1.
func bigManami(n int) string {
	var b strings.Builder
	b.WriteString(manamiHeader + "\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintln(&b, manamiLine(fmt.Sprintf("https://anilist.co/anime/%d", i), fmt.Sprintf("https://myanimelist.net/anime/%d", i+1_000_000)))
	}
	return b.String()
}

func TestOfflineRefresh(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int32
	var body atomic.Value
	body.Store(bigManami(minOfflineEntries))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		b := body.Load().(string)
		if b == "" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(b))
	}))
	defer srv.Close()
	now := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	cache := &memCache{}
	o := NewOffline(cache)
	o.URL, o.Now = srv.URL, func() time.Time { return now }

	// Before Load the embedded snapshot answers.
	if _, ok := o.DB().Lookup(ext("anilist:154587")); !ok {
		t.Fatal("no snapshot before Load")
	}
	if err := o.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got, ok := o.DB().Lookup(ext("anilist:7")); !ok || got[1].ID != "1000007" {
		t.Fatalf("fetched database: %v", got)
	}
	// Within MaxAge the cached copy is used without a request.
	o2 := NewOffline(cache)
	o2.URL, o2.Now = srv.URL, func() time.Time { return now.Add(time.Hour) }
	if err := o2.Load(ctx); err != nil || hits.Load() != 1 {
		t.Fatalf("cached load: %v, %d requests", err, hits.Load())
	}
	if _, ok := o2.DB().Lookup(ext("anilist:7")); !ok {
		t.Fatal("cached copy not installed")
	}
	// Stale and the server fails: the stale copy stays, the error is reported.
	body.Store("")
	o3 := NewOffline(cache)
	o3.URL, o3.Now = srv.URL, func() time.Time { return now.Add(8 * 24 * time.Hour) }
	if err := o3.Load(ctx); err == nil {
		t.Fatal("a failed refresh was not reported")
	}
	if _, ok := o3.DB().Lookup(ext("anilist:7")); !ok {
		t.Fatal("stale copy not used")
	}
	// A file that is too short does not replace the cached copy.
	body.Store(bigManami(5))
	if err := o3.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "only 5 entries") {
		t.Fatalf("short file: %v", err)
	}
	if _, ok := o3.DB().Lookup(ext("anilist:7")); !ok {
		t.Fatal("short file replaced the database")
	}
	// No URL: the cache or the snapshot, nothing fetched.
	o4 := NewOffline(&memCache{})
	o4.URL = ""
	before := hits.Load()
	if err := o4.Load(ctx); err != nil || hits.Load() != before {
		t.Fatalf("no URL: %v", err)
	}
	if _, ok := o4.DB().Lookup(ext("anilist:154587")); !ok {
		t.Fatal("no URL: snapshot not used")
	}
}
