// SPDX-License-Identifier: GPL-3.0-or-later

package relations

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const (
	fileV1 = "::meta\n- version: 1.0.0\n::rules\n- 1|1|10:13-24 -> 2|2|20:1-12\n"
	fileV2 = "::meta\n- version: 2.0.0\n::rules\n- 1|1|10:13-24 -> 2|2|30:1-12\n"
)

type memCache map[string][]byte

func (c memCache) CacheGet(_ context.Context, k string) ([]byte, error) {
	if v, ok := c[k]; ok {
		return v, nil
	}
	return nil, store.ErrNotFound
}

func (c memCache) CacheSet(_ context.Context, k string, v []byte, _ time.Duration) error {
	c[k] = v
	return nil
}

type server struct {
	*httptest.Server
	hits atomic.Int32
	body atomic.Value // string
	code atomic.Int32
}

func newServer(t *testing.T, body string) *server {
	t.Helper()
	s := &server{}
	s.body.Store(body)
	s.code.Store(200)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		w.WriteHeader(int(s.code.Load()))
		_, _ = w.Write([]byte(s.body.Load().(string)))
	}))
	t.Cleanup(s.Close)
	return s
}

func newMgr(c Cache, s *server, now *time.Time) *Manager {
	m := NewManager(c)
	m.URL = s.URL
	m.Now = func() time.Time { return *now }
	return m
}

func TestLoadFetchesCachesAndRefreshesDaily(t *testing.T) {
	ctx := context.Background()
	srv := newServer(t, fileV1)
	cache := memCache{}
	now := time.Unix(1_700_000_000, 0)
	m := newMgr(cache, srv, &now)

	if err := m.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if id, _, ok := m.Redirect(10, 13); !ok || id != 20 {
		t.Fatalf("redirect after fetch: %d %v", id, ok)
	}

	// Fresh cache: a new manager must not hit the network.
	srv.body.Store(fileV2)
	m2 := newMgr(cache, srv, &now)
	if err := m2.Load(ctx); err != nil || srv.hits.Load() != 1 {
		t.Fatalf("Load with fresh cache: err=%v hits=%d", err, srv.hits.Load())
	}
	if id, _, _ := m2.Redirect(10, 13); id != 20 {
		t.Errorf("fresh cache not used, id=%d", id)
	}

	// A day later it refreshes.
	now = now.Add(25 * time.Hour)
	m3 := newMgr(cache, srv, &now)
	if err := m3.Load(ctx); err != nil || srv.hits.Load() != 2 {
		t.Fatalf("Load with stale cache: err=%v hits=%d", err, srv.hits.Load())
	}
	if id, _, _ := m3.Redirect(10, 13); id != 30 {
		t.Errorf("not refreshed, id=%d", id)
	}
}

func TestLoadKeepsLastGoodCopyOnFailure(t *testing.T) {
	ctx := context.Background()
	srv := newServer(t, fileV1)
	cache := memCache{}
	now := time.Unix(1_700_000_000, 0)
	if err := newMgr(cache, srv, &now).Load(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(48 * time.Hour)

	for name, tc := range map[string]struct {
		code int
		body string
	}{
		"http error":  {500, "boom"},
		"garbage":     {200, "- not a rule\n"},
		"empty rules": {200, "::meta\n- version: 3\n::rules\n"},
	} {
		t.Run(name, func(t *testing.T) {
			srv.code.Store(int32(tc.code))
			srv.body.Store(tc.body)
			m := newMgr(cache, srv, &now)
			if err := m.Load(ctx); err == nil {
				t.Error("want refresh error")
			}
			if id, _, ok := m.Redirect(10, 13); !ok || id != 20 {
				t.Errorf("last good copy lost: %d %v", id, ok)
			}
			if string(cache[cacheKeyData]) != fileV1 {
				t.Error("cache overwritten by bad data")
			}
		})
	}
}

func TestLoadFallsBackToEmbedded(t *testing.T) {
	srv := newServer(t, "x")
	srv.code.Store(503)
	now := time.Unix(1_700_000_000, 0)
	m := newMgr(memCache{}, srv, &now)
	if err := m.Load(context.Background()); err == nil {
		t.Error("want error")
	}
	if id, ep, ok := m.Redirect(116589, 13); !ok || id != 131586 || ep != 2 {
		t.Errorf("embedded fallback not used: %d %d %v", id, ep, ok)
	}
}

func TestStoreBackedCache(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	srv := newServer(t, fileV1)
	now := time.Now()
	if err := newMgr(s, srv, &now).Load(ctx); err != nil {
		t.Fatal(err)
	}
	m := newMgr(s, srv, &now)
	if err := m.Load(ctx); err != nil || srv.hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, srv.hits.Load())
	}
}
