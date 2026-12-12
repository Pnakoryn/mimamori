// SPDX-License-Identifier: GPL-3.0-or-later

package subsplease

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestParseFeed(t *testing.T) {
	rels, err := parseFeed(fixture(t, "latest.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 6 {
		t.Fatalf("got %d releases, want 6", len(rels))
	}
	r := rels[0]
	if r.Title != "[SubsPlease] VERTEX FORCE - 04 (1080p) [3EE7F85E].mkv" {
		t.Errorf("title %q", r.Title)
	}
	// the guid RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE is the base32 form of the hash
	if r.InfoHash != "8d73c713cef468641ad825c0356b3c4072b47804" {
		t.Errorf("info hash %q", r.InfoHash)
	}
	if r.Link != "https://nyaa.si/view/2178112/torrent" || r.ViewURL != "https://nyaa.si/view/2178112" {
		t.Errorf("link %q view %q", r.Link, r.ViewURL)
	}
	if got := r.PubDate; !got.Equal(time.Date(2026, 10, 24, 9, 2, 6, 0, time.UTC)) {
		t.Errorf("pubdate %v", got)
	}
	if r.Size < 1_440_000_000 || r.Size > 1_460_000_000 { // 1.35 GiB
		t.Errorf("size %d", r.Size)
	}
	if r.Seeders != 0 || r.Trusted {
		t.Errorf("the feed has no seeders or flags: %+v", r)
	}
}

func TestParseFeedBase32(t *testing.T) {
	if got := source.NormalizeHash("RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE"); got != "8d73c713cef468641ad825c0356b3c4072b47804" {
		t.Fatalf("got %q", got)
	}
	// 20 zero bytes are 32 'A's in base32.
	if got := source.NormalizeHash("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); got != "0000000000000000000000000000000000000000" {
		t.Fatalf("got %q", got)
	}
}

func TestParseFeedEdges(t *testing.T) {
	rels, err := parseFeed(fixture(t, "edge.xml"))
	if err != nil {
		t.Fatal(err)
	}
	// The no-guid item (no magnet either) and the bad guid are skipped.
	if len(rels) != 3 {
		t.Fatalf("got %d releases: %+v", len(rels), rels)
	}
	if rels[0].InfoHash != source.NormalizeHash("RVZ4OE6O6RUGIGWYEXADK2Z4IBZLI6AE") || rels[0].Link[:7] != "magnet:" || rels[0].ViewURL != "" {
		t.Errorf("magnet item: %+v", rels[0])
	}
	if rels[1].InfoHash != "8d6bc4f3cee8d4350e2c3b1b5a3c2d1e0f9a8b7c" || rels[1].Size != 734527488 {
		t.Errorf("hex guid item: %+v", rels[1])
	}
	if !rels[2].PubDate.IsZero() || rels[2].Size != 0 {
		t.Errorf("item without size and with a bad date: %+v", rels[2])
	}
}

func TestParseFeedGarbage(t *testing.T) {
	if _, err := parseFeed([]byte("not xml <")); err == nil {
		t.Fatal("garbage parsed")
	}
}

func TestFeedURL(t *testing.T) {
	for res, want := range map[string]string{"": "/rss/?t&r=1080", "720": "/rss/?t&r=720"} {
		c, err := New(Options{BaseURL: "http://example.test/", Resolution: res})
		if err != nil {
			t.Fatal(err)
		}
		if got := c.feedURL(); got != "http://example.test"+want {
			t.Errorf("resolution %q: %s", res, got)
		}
	}
	if _, err := New(Options{Resolution: "4k"}); err == nil {
		t.Error("resolution 4k accepted")
	}
	if _, err := New(Options{BaseURL: "ftp://x"}); err == nil {
		t.Error("ftp base accepted")
	}
}

func TestTextSearchIsRefused(t *testing.T) {
	c, _ := New(Options{})
	if _, err := c.Search(context.Background(), source.Query{Text: "frieren"}); err == nil {
		t.Fatal("a text search succeeded")
	}
}

type fakeStore struct {
	cache map[string][]byte
	rels  map[string]store.Release
}

func newFakeStore() *fakeStore {
	return &fakeStore{cache: map[string][]byte{}, rels: map[string]store.Release{}}
}

func (f *fakeStore) CacheGet(_ context.Context, k string) ([]byte, error) {
	if v, ok := f.cache[k]; ok {
		return v, nil
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) CacheSet(_ context.Context, k string, v []byte, _ time.Duration) error {
	f.cache[k] = v
	return nil
}

func (f *fakeStore) UpsertRelease(_ context.Context, r store.Release, _ time.Time) error {
	f.rels[r.InfoHash] = r
	return nil
}

func (f *fakeStore) GetRelease(_ context.Context, h string) (store.Release, error) {
	if r, ok := f.rels[h]; ok {
		return r, nil
	}
	return store.Release{}, store.ErrNotFound
}

// The feed is requested once per cache period, with the torrent variant of the resolution
// and a real User-Agent, and a release nyaa stored keeps its nyaa row.
func TestSearchCachesAndKeepsNyaaRows(t *testing.T) {
	var hits atomic.Int32
	var gotQuery, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotQuery, gotUA = r.URL.RawQuery, r.Header.Get("User-Agent")
		_, _ = w.Write(fixture(t, "latest.xml"))
	}))
	defer srv.Close()
	st := newFakeStore()
	first, _ := parseFeed(fixture(t, "latest.xml"))
	st.rels[first[0].InfoHash] = store.Release{InfoHash: first[0].InfoHash, Source: "nyaa", Title: "nyaa copy", Seeders: 42, Trusted: true}

	c, err := New(Options{BaseURL: srv.URL, MinInterval: time.Millisecond, Store: st, Resolution: "720"})
	if err != nil {
		t.Fatal(err)
	}
	var rels []source.Release
	for range 2 {
		if rels, err = c.Search(context.Background(), source.Query{User: "ignored", Category: "1_2"}); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("%d requests for two searches, want 1 (cache)", hits.Load())
	}
	if gotQuery != "t&r=720" || gotUA == "" || gotUA == "Go-http-client/1.1" {
		t.Errorf("query %q user agent %q", gotQuery, gotUA)
	}
	if rels[0].Source != "nyaa" || rels[0].Seeders != 42 {
		t.Errorf("the nyaa copy should win: %+v", rels[0])
	}
	if st.rels[first[0].InfoHash].Source != "nyaa" {
		t.Error("the nyaa row was overwritten")
	}
	if r := st.rels[first[1].InfoHash]; r.Source != "subsplease" || r.Size == 0 || r.PubDate == nil {
		t.Errorf("new release not stored: %+v", r)
	}
	if rels[1].Source != "subsplease" {
		t.Errorf("source %q", rels[1].Source)
	}
}

func TestSchedule(t *testing.T) {
	body, err := os.ReadFile("testdata/schedule.json")
	if err != nil {
		t.Fatal(err)
	}
	es, err := parseSchedule(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 8 {
		t.Fatalf("%d entries, want 8", len(es))
	}
	var got *ScheduleEntry
	for i := range es {
		if es[i].Page == "kyouran-reijou-nia-liston" {
			got = &es[i]
		}
	}
	if got == nil || got.Weekday != time.Tuesday || got.Time != "12:55" {
		t.Errorf("Nia Liston entry: %+v", got)
	}
	if _, err := parseSchedule([]byte(`{"tz":"UTC"}`)); err == nil {
		t.Error("a body without schedule parsed")
	}
}

func TestScheduleFetchCachesAndDetectsProtection(t *testing.T) {
	body, _ := os.ReadFile("testdata/schedule.json")
	challenge, _ := os.ReadFile("testdata/ddos-challenge.html")
	var n int
	serve := body
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.URL.Path != "/api/" || r.URL.Query().Get("f") != "schedule" || r.URL.Query().Get("tz") != "UTC" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write(serve)
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, Store: newFakeStore(), MinInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		es, err := c.Schedule(context.Background())
		if err != nil || len(es) != 8 {
			t.Fatalf("%d entries, %v", len(es), err)
		}
	}
	if n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
	serve = challenge
	c2, _ := New(Options{BaseURL: srv.URL, MinInterval: time.Millisecond})
	if _, err := c2.Schedule(context.Background()); !errors.Is(err, source.ErrBlocked) {
		t.Errorf("protection page: %v", err)
	}
}
