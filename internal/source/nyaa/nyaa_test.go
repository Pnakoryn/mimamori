// SPDX-License-Identifier: GPL-3.0-or-later

package nyaa

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if d <= 0 {
		return nil
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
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

func TestParseFeedFixture(t *testing.T) {
	rels, err := parseFeed(fixture(t, "search.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 40 {
		t.Fatalf("got %d releases, want 40", len(rels))
	}
	r := rels[0]
	if r.InfoHash != "bc25231f657d115e61e68d0e124d3ff5ec101f69" ||
		r.Title != "[SubsPlease] Sousou no Frieren S2 (01-10) (1080p) [Batch]" ||
		r.Link != "https://nyaa.si/download/2115493.torrent" ||
		r.ViewURL != "https://nyaa.si/view/2115493" ||
		r.Category != "1_2" || r.Seeders != 245 || r.Leechers != 12 || r.Downloads != 9577 ||
		!r.Trusted || r.Remake || r.Source != "nyaa" {
		t.Errorf("unexpected first release: %+v", r)
	}
	gib := float64(1 << 30)
	if want := int64(13.7 * gib); r.Size < want-1 || r.Size > want+1 {
		t.Errorf("size = %d, want about %d", r.Size, want)
	}
	if want := time.Date(2026, 5, 29, 17, 5, 37, 0, time.UTC); !r.PubDate.Equal(want) {
		t.Errorf("pubDate = %v, want %v", r.PubDate, want)
	}
	for _, r := range rels {
		if r.InfoHash == "" || r.Size == 0 || r.PubDate.IsZero() {
			t.Errorf("incomplete release: %+v", r)
		}
	}
}

func TestParseFeedEmpty(t *testing.T) {
	rels, err := parseFeed(fixture(t, "empty.xml"))
	if err != nil || len(rels) != 0 {
		t.Fatalf("got %v, %v; want no releases and no error", rels, err)
	}
}

func TestParseFeedFlags(t *testing.T) {
	const doc = `<rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa" version="2.0"><channel>
<item><title>a</title><nyaa:infoHash>ABCDEF</nyaa:infoHash><nyaa:trusted>No</nyaa:trusted><nyaa:remake>Yes</nyaa:remake><nyaa:size>512 MiB</nyaa:size></item>
<item><title>no hash</title></item></channel></rss>`
	rels, err := parseFeed([]byte(doc))
	if err != nil || len(rels) != 1 {
		t.Fatalf("got %v, %v", rels, err)
	}
	if r := rels[0]; r.InfoHash != "abcdef" || r.Trusted || !r.Remake || r.Size != 512<<20 {
		t.Errorf("unexpected: %+v", r)
	}
}

func TestParseFeedRejectsHTML(t *testing.T) {
	if _, err := parseFeed(fixture(t, "error.html")); err == nil {
		t.Fatal("expected an error for an HTML document")
	}
}

// server replies from handler and counts requests.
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

func serveXML(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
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

func TestSearchBuildsRequest(t *testing.T) {
	var got *http.Request
	ts, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		serveXML(fixture(t, "empty.xml"))(w, r)
	})
	c := newClient(t, ts, Options{UserAgent: "test-agent/1"})
	if _, err := c.Search(context.Background(), source.Query{Text: "frieren 1080p", Category: "1_2", Filter: 2, User: "subsplease"}); err != nil {
		t.Fatal(err)
	}
	q := got.URL.Query()
	for k, want := range map[string]string{"page": "rss", "q": "frieren 1080p", "c": "1_2", "f": "2", "u": "subsplease"} {
		if q.Get(k) != want {
			t.Errorf("param %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if got.URL.Path != "/" || got.Header.Get("User-Agent") != "test-agent/1" {
		t.Errorf("path %q, UA %q", got.URL.Path, got.Header.Get("User-Agent"))
	}

	// Without a user the u parameter is omitted; empty category means all.
	if u := c.searchURL(source.Query{Text: "x"}); u != ts.URL+"/?c=0_0&f=0&page=rss&q=x" {
		t.Errorf("url = %s", u)
	}
}

func TestSearchDefaultUserAgent(t *testing.T) {
	var ua string
	ts, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		serveXML(fixture(t, "empty.xml"))(w, r)
	})
	if _, err := newClient(t, ts, Options{}).Search(context.Background(), source.Query{}); err != nil {
		t.Fatal(err)
	}
	if ua == "" || ua == "Go-http-client/1.1" {
		t.Errorf("User-Agent = %q", ua)
	}
}

func TestSearchBlocked(t *testing.T) {
	cases := map[string]struct {
		file   string
		status int
	}{
		"html with 200":           {"error.html", http.StatusOK},
		"ddos challenge 403":      {"ddos-challenge.html", http.StatusForbidden},
		"ddos challenge 503":      {"ddos-challenge.html", http.StatusServiceUnavailable},
		"ddos challenge with 200": {"ddos-challenge.html", http.StatusOK},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := fixture(t, tc.file)
			ts, n := server(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write(body)
			})
			_, err := newClient(t, ts, Options{}).Search(context.Background(), source.Query{})
			if !errors.Is(err, source.ErrBlocked) {
				t.Fatalf("err = %v, want ErrBlocked", err)
			}
			if n.Load() != 1 {
				t.Errorf("%d requests, want 1 (no retry on a protection page)", n.Load())
			}
		})
	}
}

func TestSearchNotFoundIsStatusError(t *testing.T) {
	body := fixture(t, "error.html")
	ts, _ := server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(body)
	})
	_, err := newClient(t, ts, Options{}).Search(context.Background(), source.Query{})
	var se *source.StatusError
	if !errors.As(err, &se) || se.Code != 404 {
		t.Fatalf("err = %v, want StatusError 404", err)
	}
}

func TestSearchBackoffThenSuccess(t *testing.T) {
	clk := newFakeClock()
	var times []time.Time
	var mu sync.Mutex
	ts, n := server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, clk.Now())
		mu.Unlock()
		if len(times) < 3 {
			if len(times) == 1 {
				w.Header().Set("Retry-After", "20")
				w.WriteHeader(http.StatusTooManyRequests)
			} else {
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		}
		serveXML(fixture(t, "search.xml"))(w, r)
	})
	c := newClient(t, ts, Options{Clock: clk, Backoff: 5 * time.Second, MinInterval: 3 * time.Second})
	rels, err := c.Search(context.Background(), source.Query{Text: "x"})
	if err != nil || len(rels) != 40 {
		t.Fatalf("got %d releases, %v", len(rels), err)
	}
	if n.Load() != 3 {
		t.Fatalf("%d requests, want 3", n.Load())
	}
	if d := times[1].Sub(times[0]); d < 20*time.Second {
		t.Errorf("retry after 429 came after %v, want >= Retry-After 20s", d)
	}
	if d := times[2].Sub(times[1]); d < 10*time.Second {
		t.Errorf("second retry came after %v, want >= doubled backoff 10s", d)
	}
}

func TestSearchGivesUpAfterRetries(t *testing.T) {
	ts, n := server(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	_, err := newClient(t, ts, Options{MaxRetries: 2}).Search(context.Background(), source.Query{})
	var se *source.StatusError
	if !errors.As(err, &se) || se.Code != 503 {
		t.Fatalf("err = %v, want StatusError 503", err)
	}
	if n.Load() != 3 {
		t.Errorf("%d requests, want 3 (1 + 2 retries)", n.Load())
	}
}

func TestSearchRateLimitedAcrossCalls(t *testing.T) {
	clk := newFakeClock()
	ts, _ := server(t, serveXML(fixture(t, "empty.xml")))
	c := newClient(t, ts, Options{Clock: clk, MinInterval: 3 * time.Second})
	t0 := clk.Now()
	for i := range 4 {
		if _, err := c.Search(context.Background(), source.Query{Text: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	if got := clk.Now().Sub(t0); got < 9*time.Second {
		t.Errorf("4 requests took %v of fake time, want >= 9s", got)
	}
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

func TestSearchCachesAndPersists(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	ts, n := server(t, serveXML(fixture(t, "search.xml")))
	c := newClient(t, ts, Options{Store: st})

	q := source.Query{Text: "frieren", Category: "1_2"}
	first, err := c.Search(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Search(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 1 {
		t.Errorf("%d requests, want 1 (second answered from cache)", n.Load())
	}
	if len(first) != 40 || len(second) != 40 {
		t.Errorf("got %d and %d releases", len(first), len(second))
	}
	if _, err := c.Search(ctx, source.Query{Text: "other"}); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Errorf("a different query must not hit the cache; %d requests", n.Load())
	}

	rel, err := st.GetRelease(ctx, first[0].InfoHash)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Seeders != 245 || !rel.Trusted || rel.Source != "nyaa" || rel.PubDate == nil {
		t.Errorf("stored release = %+v", rel)
	}
}

func TestSearchNeverCachesBlockedPages(t *testing.T) {
	st := openStore(t)
	body := fixture(t, "ddos-challenge.html")
	ts, n := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	c := newClient(t, ts, Options{Store: st})
	for range 2 {
		if _, err := c.Search(context.Background(), source.Query{Text: "x"}); !errors.Is(err, source.ErrBlocked) {
			t.Fatalf("err = %v", err)
		}
	}
	if n.Load() != 2 {
		t.Errorf("%d requests, want 2", n.Load())
	}
}

func TestNewRejectsBadBaseURL(t *testing.T) {
	if _, err := New(Options{BaseURL: "not a url"}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestNewSharesLimiterPerHost(t *testing.T) {
	a, _ := New(Options{BaseURL: "https://shared.example"})
	b, _ := New(Options{BaseURL: "https://shared.example", CacheTTL: -1})
	c, _ := New(Options{BaseURL: "https://other.example"})
	if a.lim != b.lim || a.lim == c.lim {
		t.Error("real-time clients must share a limiter per host")
	}
}
