// SPDX-License-Identifier: GPL-3.0-or-later

package animetosho

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// fakeClock only moves when something sleeps.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d > 0 {
		c.mu.Lock()
		c.now = c.now.Add(d)
		c.mu.Unlock()
	}
	return nil
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

func serveBody(status int, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

func newClient(t *testing.T, ts *httptest.Server, o Options) *Client {
	t.Helper()
	o.BaseURL = ts.URL
	if o.Clock == nil {
		o.Clock = newFakeClock()
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestParseFeed(t *testing.T) {
	rels, err := parseFeed(fixture(t, "search.json"), nyaaBase)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 8 {
		t.Fatalf("got %d releases", len(rels))
	}
	// A real item: status "skipped" is kept (the torrent is all we need), the hash is lower-case.
	r := rels[0]
	if r.InfoHash != "2fd2133f28fbd29021b775c17c8e1cf5aceb9a15" || r.Size != 33343733854 || r.Seeders != 1 ||
		r.Leechers != 242 || r.ViewURL != "https://nyaa.si/view/2106580" || r.Link != "https://nyaa.si/download/2106580.torrent" ||
		r.PubDate.Unix() != 1778014227 {
		t.Errorf("real release = %+v", r)
	}
	// An item without a nyaa id links to AnimeTosho's own page.
	if n := rels[2]; !strings.HasPrefix(n.ViewURL, "https://animetosho.org/view/") || !strings.Contains(n.Link, "nekobt") {
		t.Errorf("non-nyaa release = %+v", n)
	}
}

func TestParseFeedEdgeCases(t *testing.T) {
	rels, err := parseFeed(fixture(t, "edge.json"), nyaaBase)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 2 { // the third entry has no info hash
		t.Fatalf("got %d releases: %+v", len(rels), rels)
	}
	a := rels[0]
	if a.Source != "animetosho" || a.InfoHash != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ||
		a.Size != 1468006400 || a.Seeders != 120 || a.Leechers != 4 || a.Downloads != 900 {
		t.Errorf("release 0 = %+v", a)
	}
	if a.ViewURL != "https://nyaa.si/view/1700001" || a.Link == "" || a.PubDate.Unix() != 1706300000 {
		t.Errorf("release 0 links/date = %+v", a)
	}
	if b := rels[1]; b.Link != "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" ||
		b.ViewURL != "https://animetosho.org/view/judas-sousou-no-frieren-s01e27.n700002" {
		t.Errorf("release 1 = %+v", b)
	}
}

func TestParseFeedEmptyAndError(t *testing.T) {
	rels, err := parseFeed(fixture(t, "empty.json"), nyaaBase)
	if err != nil || len(rels) != 0 {
		t.Fatalf("empty: %v, %v", rels, err)
	}
	if _, err := parseFeed(fixture(t, "error.json"), nyaaBase); err == nil {
		t.Error("error object should be an error")
	}
	if _, err := parseFeed([]byte("nope"), nyaaBase); err == nil {
		t.Error("garbage should be an error")
	}
}

func TestSearchBuildsRequest(t *testing.T) {
	var got *http.Request
	ts, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		serveBody(200, fixture(t, "empty.json"))(w, r)
	})
	c := newClient(t, ts, Options{UserAgent: "test-agent/1"})
	// Category, filter and uploader mean nothing to AnimeTosho.
	if _, err := c.Search(context.Background(), source.Query{Text: "frieren 1080p", Category: "1_2", Filter: 2, User: "x"}); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/feed/json" || got.URL.Query().Get("q") != "frieren 1080p" || got.Header.Get("User-Agent") != "test-agent/1" {
		t.Errorf("request = %s, UA %q", got.URL, got.Header.Get("User-Agent"))
	}
	if len(got.URL.Query()) != 2 {
		t.Errorf("unexpected parameters: %s", got.URL.RawQuery)
	}
}

func TestSearchRejectsFeedQueries(t *testing.T) {
	ts, n := server(t, serveBody(200, []byte("[]")))
	if _, err := newClient(t, ts, Options{}).Search(context.Background(), source.Query{User: "subsplease"}); err == nil {
		t.Error("a query without text should fail")
	}
	if n.Load() != 0 {
		t.Error("no request expected")
	}
}

func TestSearchBlocked(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   []byte
	}{
		"challenge 403": {http.StatusForbidden, fixture(t, "ddos-challenge.html")},
		"challenge 503": {http.StatusServiceUnavailable, fixture(t, "ddos-challenge.html")},
		"challenge 200": {http.StatusOK, fixture(t, "ddos-challenge.html")},
		"html 200":      {http.StatusOK, []byte("<!DOCTYPE html><html><body>oops</body></html>")},
	} {
		t.Run(name, func(t *testing.T) {
			ts, _ := server(t, serveBody(tc.status, tc.body))
			_, err := newClient(t, ts, Options{MaxRetries: -1}).Search(context.Background(), source.Query{Text: "x"})
			if !errors.Is(err, source.ErrBlocked) {
				t.Fatalf("err = %v, want ErrBlocked", err)
			}
		})
	}
}

// The site's "Feed disabled" 403 names the cause, is not retried, and is still a
// StatusError for callers that only know those; a plain 403 is not mistaken for it.
func TestSearchFeedDisabled(t *testing.T) {
	ts, n := server(t, serveBody(http.StatusForbidden, fixture(t, "feed-disabled.html")))
	_, err := newClient(t, ts, Options{MaxRetries: 3}).Search(context.Background(), source.Query{Text: "x"})
	var se *source.StatusError
	switch {
	case !errors.Is(err, ErrFeedDisabled):
		t.Fatalf("err = %v, want ErrFeedDisabled", err)
	case !errors.As(err, &se) || se.Code != http.StatusForbidden:
		t.Errorf("err = %v, want it to match a 403 StatusError too", err)
	case errors.Is(err, source.ErrBlocked):
		t.Errorf("err = %v matches ErrBlocked", err)
	case n.Load() != 1:
		t.Errorf("%d requests, want 1 (no retry)", n.Load())
	case !strings.Contains(err.Error(), "animetosho.enabled = false"):
		t.Errorf("err = %q does not say how to turn the source off", err)
	}

	ts, _ = server(t, serveBody(http.StatusForbidden, []byte("<html><body>Forbidden</body></html>")))
	_, err = newClient(t, ts, Options{}).Search(context.Background(), source.Query{Text: "x"})
	if errors.Is(err, ErrFeedDisabled) || !errors.As(err, &se) || se.Code != http.StatusForbidden {
		t.Errorf("plain 403: err = %v, want a 403 StatusError only", err)
	}
}

func TestSearchStatusAndRetries(t *testing.T) {
	ts, n := server(t, serveBody(http.StatusNotFound, []byte("nope")))
	_, err := newClient(t, ts, Options{}).Search(context.Background(), source.Query{Text: "x"})
	var se *source.StatusError
	if !errors.As(err, &se) || se.Code != 404 || n.Load() != 1 {
		t.Fatalf("err = %v after %d requests", err, n.Load())
	}

	ts, n = server(t, serveBody(http.StatusServiceUnavailable, nil))
	_, err = newClient(t, ts, Options{MaxRetries: 2}).Search(context.Background(), source.Query{Text: "x"})
	if !errors.As(err, &se) || se.Code != 503 || n.Load() != 3 {
		t.Fatalf("err = %v after %d requests, want 503 after 3", err, n.Load())
	}
}

func TestSearchBackoffThenSuccess(t *testing.T) {
	clk := newFakeClock()
	start := clk.Now()
	var times []time.Time
	var mu sync.Mutex
	ts, n := server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, clk.Now())
		first := len(times) == 1
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "20")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		serveBody(200, fixture(t, "empty.json"))(w, r)
	})
	if _, err := newClient(t, ts, Options{Clock: clk}).Search(context.Background(), source.Query{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 || times[1].Sub(times[0]) < 20*time.Second || times[0].Before(start) {
		t.Errorf("requests %d, gap %v; the Retry-After must be honoured", n.Load(), times[1].Sub(times[0]))
	}
}

func TestRequestsAreSpaced(t *testing.T) {
	clk := newFakeClock()
	var times []time.Time
	ts, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		times = append(times, clk.Now())
		serveBody(200, []byte("[]"))(w, r)
	})
	c := newClient(t, ts, Options{Clock: clk, CacheTTL: -1})
	for _, q := range []string{"a", "b", "c"} {
		if _, err := c.Search(context.Background(), source.Query{Text: q}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < 5*time.Second {
			t.Errorf("gap %d = %v, want at least the default 5s", i, times[i].Sub(times[i-1]))
		}
	}
}

func TestSearchCachesAndPersists(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	ts, n := server(t, serveBody(200, fixture(t, "search.json")))
	c := newClient(t, ts, Options{Store: st})
	q := source.Query{Text: "frieren"}
	first, err := c.Search(ctx, q)
	if err != nil || len(first) != 8 {
		t.Fatalf("first: %v, %v", first, err)
	}
	if _, err := c.Search(ctx, q); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 1 {
		t.Errorf("requests = %d, want 1 (second answer cached)", n.Load())
	}
	got, err := st.GetRelease(ctx, first[0].InfoHash)
	if err != nil || got.Source != "animetosho" || got.Size != 33343733854 {
		t.Errorf("stored = %+v, %v", got, err)
	}
}

func TestNyaaRowWinsOverDuplicate(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	const hash = "2fd2133f28fbd29021b775c17c8e1cf5aceb9a15"
	nyaaRow := store.Release{InfoHash: hash, Source: "nyaa", Title: "nyaa title",
		Link: "https://nyaa.si/download/1.torrent", ViewURL: "https://nyaa.si/view/1", Seeders: 5, Trusted: true}
	if err := st.UpsertRelease(ctx, nyaaRow, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	ts, _ := server(t, serveBody(200, fixture(t, "search.json")))
	rels, err := newClient(t, ts, Options{Store: st}).Search(ctx, source.Query{Text: "frieren"})
	if err != nil {
		t.Fatal(err)
	}
	if rels[0].Source != "nyaa" || !rels[0].Trusted || rels[0].Seeders != 5 {
		t.Errorf("duplicate should be the nyaa copy: %+v", rels[0])
	}
	if rels[1].Source != "animetosho" || len(rels) != 8 {
		t.Errorf("new release should stay animetosho: %+v", rels[1])
	}
	got, _ := st.GetRelease(ctx, hash)
	if got.Source != "nyaa" || !got.Trusted {
		t.Errorf("stored row was overwritten: %+v", got)
	}
}

func TestNewRejectsBadBaseURL(t *testing.T) {
	if _, err := New(Options{BaseURL: "not a url"}); err == nil {
		t.Error("expected an error")
	}
}
