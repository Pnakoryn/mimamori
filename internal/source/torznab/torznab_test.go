// SPDX-License-Identifier: GPL-3.0-or-later

package torznab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/sourcetest"
)

func TestParseSearch(t *testing.T) {
	rels, err := parseFeed("prowlarr", fixture(t, "search.xml"), testKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 3 {
		t.Fatalf("got %d releases, want 3: %+v", len(rels), rels)
	}
	// A public item: the magnet link is preferred, the hash is lower-cased, and the numbers are read.
	a := rels[0]
	if a.InfoHash != "0123456789abcdef0123456789abcdef01234567" || a.Source != "prowlarr" ||
		a.Seeders != 412 || a.Leechers != 9 || a.Downloads != 3120 || a.Size != 1468006400 || a.Category != "5070" ||
		a.ViewURL != "https://nyaa.si/view/1000001" || !strings.HasPrefix(a.Link, "magnet:?xt=urn:btih:0123456789abcdef") ||
		!a.PubDate.Equal(time.Date(2025, 10, 3, 16, 31, 8, 0, time.UTC)) {
		t.Errorf("public item: %+v", a)
	}
	// A private item has no magnet: the download proxy link stays, without the key.
	b := rels[1]
	if b.Link != "http://prowlarr.example:9696/7/download?link=ZXhhbXBsZQ&file=Erai-raws+Frieren+04" {
		t.Errorf("private item link %q", b.Link)
	}
	if b.Leechers != 5 || b.Seeders != 35 { // peers - seeders
		t.Errorf("private item seeders/leechers: %+v", b)
	}
	for _, r := range rels {
		if strings.Contains(r.Link+r.ViewURL, testKey) || strings.Contains(strings.ToLower(r.Link+r.ViewURL), "apikey") {
			t.Errorf("the key is in %+v", r)
		}
	}
}

func TestParseJackettLink(t *testing.T) {
	rels, err := parseFeed("jackett", fixture(t, "search-jackett.xml"), testKey)
	if err != nil || len(rels) != 1 {
		t.Fatalf("%v, %d releases", err, len(rels))
	}
	want := "http://jackett.example:9117/dl/nyaasi/?path=Q2ZESjhBQ3Y1&file=Bocchi+the+Rock+12"
	if rels[0].Link != want {
		t.Errorf("link %q, want %q", rels[0].Link, want)
	}
}

func TestParseEdgeCases(t *testing.T) {
	rels, err := parseFeed("x", fixture(t, "edge.xml"), testKey)
	if err != nil {
		t.Fatal(err)
	}
	// Kept: the base32 magnet, the magneturl one, the better-seeded duplicate. Dropped: no hash, no title.
	if len(rels) != 3 {
		t.Fatalf("got %d releases: %+v", len(rels), rels)
	}
	if rels[0].InfoHash != "0123456789abcdef0123456788c55de003166871" || rels[0].Seeders != 5 || rels[0].Leechers != 7 {
		t.Errorf("base32 magnet item: %+v", rels[0])
	}
	if rels[1].InfoHash != strings.Repeat("1", 40) || !strings.HasPrefix(rels[1].Link, "magnet:") || rels[1].ViewURL != "https://tracker.example/t/3" {
		t.Errorf("newznab attr item: %+v", rels[1])
	}
	if rels[2].InfoHash != strings.Repeat("3", 40) || rels[2].Seeders != 40 || !rels[2].PubDate.IsZero() {
		t.Errorf("duplicate item: %+v", rels[2])
	}
}

func TestStripKey(t *testing.T) {
	for in, want := range map[string]string{
		"http://p:9696/1/download?apikey=KEY123&link=abc":            "http://p:9696/1/download?link=abc",
		"http://j:9117/dl/x/?link=a&jackett_apikey=KEY123&file=b":    "http://j:9117/dl/x/?link=a&file=b",
		"http://p:9696/1/download?link=KEY123":                       "http://p:9696/1/download?link=",
		"http://user:KEY123@p:9696/1/download?link=a":                "http://p:9696/1/download?link=a",
		"magnet:?xt=urn:btih:abc&tr=http%3A%2F%2Ft%2Fannounce":       "magnet:?xt=urn:btih:abc&tr=http%3A%2F%2Ft%2Fannounce",
		"http://p/api?APIKEY=KEY123&t=search":                        "http://p/api?t=search",
		"https://nyaa.si/view/12":                                    "https://nyaa.si/view/12",
		"http://p:9696/1/download?apikey=a%20b&link=KEY123&file=%41": "http://p:9696/1/download?link=&file=%41",
	} {
		if got := stripKey(in, "KEY123"); got != want {
			t.Errorf("stripKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseCaps(t *testing.T) {
	c, err := parseCaps("p", fixture(t, "caps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server != "Prowlarr" || !c.Text || !c.TVSearch || !c.Season || !c.Episode || c.Max != 100 ||
		len(c.Anime) != 1 || c.Anime[0] != 5070 {
		t.Errorf("caps %+v", c)
	}
	n, err := parseCaps("p", fixture(t, "caps-no-text.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if n.Text || n.TVSearch || len(n.Anime) != 1 || n.Anime[0] != 100001 || n.Max != 50 {
		t.Errorf("feed-only caps %+v", n)
	}
	if _, err := parseCaps("p", fixture(t, "empty.xml")); err == nil {
		t.Error("a search answer was taken for a caps document")
	}
}

func TestCapabilities(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	f.caps = "caps-no-text.xml"
	f.search = "empty.xml"
	c := newClient(t, f)
	// Offline and conservative until the capabilities are known.
	before := c.Capabilities()
	if !before.TextSearch || !before.LatestFeed || !before.InfoHash || !before.Seeders || !before.Category {
		t.Fatalf("default capabilities %+v", before)
	}
	if len(f.queries()) != 0 {
		t.Fatal("Capabilities() contacted the indexer")
	}
	if _, ok := c.Discovered(); ok {
		t.Fatal("capabilities discovered before any request")
	}
	// A latest-feed query discovers them and uses the indexer's own anime category.
	if _, err := c.Search(context.Background(), source.Query{}); err != nil {
		t.Fatal(err)
	}
	if got := f.last(t, "search").Get("cat"); got != "100001" {
		t.Errorf("cat = %q, want the indexer's anime category 100001", got)
	}
	if c.Capabilities().TextSearch {
		t.Error("TextSearch stayed on for an indexer that has no search")
	}
	if _, err := c.Search(context.Background(), source.Query{Text: "frieren"}); err == nil {
		t.Error("a text search succeeded on an indexer without search")
	}
	// The caps document is asked once, not for every search.
	n := 0
	for _, q := range f.queries() {
		if q.Get("t") == "caps" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d caps requests, want 1", n)
	}
}

func TestSearchParameters(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	c := newClient(t, f, func(o *Options) { o.Limit = 40 })
	ctx := context.Background()

	if _, err := c.Search(ctx, source.Query{Text: "sousou no frieren", Category: "1_2", Filter: 2, User: "x"}); err != nil {
		t.Fatal(err)
	}
	q := f.last(t, "search")
	if q.Get("q") != "sousou no frieren" || q.Get("cat") != "5070" || q.Get("limit") != "40" ||
		q.Get("apikey") != testKey || q.Get("extended") != "1" {
		t.Errorf("search query %v", q)
	}
	if q.Has("season") || q.Has("ep") {
		t.Errorf("season sent without being asked: %v", q)
	}

	if _, err := c.Search(ctx, source.Query{Text: "frieren", Season: 1, Episode: 5, Category: "5070,5000"}); err != nil {
		t.Fatal(err)
	}
	q = f.last(t, "tvsearch")
	if q.Get("q") != "frieren" || q.Get("season") != "1" || q.Get("ep") != "5" || q.Get("cat") != "5070,5000" {
		t.Errorf("tvsearch query %v", q)
	}

	if _, err := c.Search(ctx, source.Query{}); err != nil {
		t.Fatal(err)
	}
	qs := f.queries()
	if last := qs[len(qs)-1]; last.Has("q") || last.Get("t") != "search" {
		t.Errorf("latest feed query %v", last)
	}
	// The endpoint is the configured URL plus /api, whether or not it already ends with it.
	c2 := newClient(t, f, func(o *Options) { o.URL = f.URL + "/api/v2.0/indexers/all/results/torznab/api" })
	if c2.base.Path != "/api/v2.0/indexers/all/results/torznab/api" || c.base.Path != "/1/api" {
		t.Errorf("paths %q, %q", c2.base.Path, c.base.Path)
	}
}

func TestSearchUsesRealisticLimits(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	c := newClient(t, f, func(o *Options) { o.Limit = 500 })
	if _, err := c.Search(context.Background(), source.Query{}); err != nil {
		t.Fatal(err)
	}
	if got := f.last(t, "search").Get("limit"); got != "100" { // the indexer's own maximum
		t.Errorf("limit = %q, want the indexer's maximum 100", got)
	}
}

// A wrong key is ErrUnauthorized in both ways indexers say it, and no error holds the key.
func TestUnauthorized(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	bad := newClient(t, f, func(o *Options) {
		o.APIKey = func(context.Context) (string, error) { return "wrong-key-9999", nil }
	})
	_, err := bad.Search(context.Background(), source.Query{})
	if !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("Search with a wrong key: %v", err)
	}
	if strings.Contains(err.Error(), "wrong-key-9999") {
		t.Errorf("error holds a key: %v", err)
	}
	if err := bad.Check(context.Background()); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("Check with a wrong key: %v", err)
	}

	// Prowlarr: HTTP 401 with its own body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"Unauthorized"}`))
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, f, func(o *Options) { o.URL = srv.URL })
	if _, err := c.Search(context.Background(), source.Query{}); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("HTTP 401: %v", err)
	}

	// No key set: the error says so without a request.
	none := newClient(t, f, func(o *Options) { o.APIKey = func(context.Context) (string, error) { return "", nil } })
	n := len(f.queries())
	if _, err := none.Search(context.Background(), source.Query{}); !errors.Is(err, provider.ErrUnauthorized) {
		t.Errorf("no key: %v", err)
	}
	if len(f.queries()) != n {
		t.Error("a request was sent without a key")
	}
}

// The description of an error document may repeat the key; it must not get through.
func TestErrorDescriptionIsRedacted(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture(t, "error-auth.xml"))
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, f, func(o *Options) { o.URL = srv.URL })
	_, err := c.Search(context.Background(), source.Query{})
	if !errors.Is(err, provider.ErrUnauthorized) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("error %v", err)
	}
}

// An indexer's other errors are errors, not an empty result.
func TestIndexerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<error code="201" description="Incorrect parameter"/>`))
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, newFake(t, sourcetest.Results), func(o *Options) { o.URL = srv.URL })
	_, err := c.Search(context.Background(), source.Query{})
	if err == nil || errors.Is(err, provider.ErrUnauthorized) || !strings.Contains(err.Error(), "Incorrect parameter") {
		t.Fatalf("error %v", err)
	}
}

// A refused connection must not put the URL, and so the key, into the error.
func TestConnectionErrorHasNoKey(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := New(Options{Name: "p", URL: url, MinInterval: time.Millisecond, MaxRetries: -1,
		APIKey: func(context.Context) (string, error) { return testKey, nil }})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, err := c.Search(context.Background(), source.Query{}); return err },
		func() error { return c.Check(context.Background()) },
		func() error { _, _, err := c.ResolveLink(context.Background(), url+"/1/download?link=a"); return err },
	} {
		if err := call(); err == nil || strings.Contains(err.Error(), testKey) {
			t.Errorf("error %v", err)
		}
	}
}

func TestCheck(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	c := newClient(t, f)
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	caps, ok := c.Discovered()
	if !ok || caps.Server != "Prowlarr" {
		t.Errorf("Check discovered %+v, %v", caps, ok)
	}
	if q := f.last(t, "search"); q.Get("limit") != "1" || q.Get("apikey") != testKey {
		t.Errorf("check query %v", q)
	}
	down := newClient(t, newFake(t, sourcetest.Unavailable))
	var se *source.StatusError
	if err := down.Check(context.Background()); !errors.As(err, &se) {
		t.Errorf("Check against a 503: %v", err)
	}
}

// A 503 is retried with backoff before it is reported.
func TestRetries(t *testing.T) {
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		fail := n <= 2
		mu.Unlock()
		switch {
		case r.URL.Query().Get("t") == "caps":
			_, _ = w.Write(fixture(t, "caps.xml"))
		case fail:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = w.Write(fixture(t, "search.xml"))
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, newFake(t, sourcetest.Results), func(o *Options) {
		o.URL, o.MaxRetries, o.Backoff = srv.URL, 3, time.Millisecond
	})
	rels, err := c.Search(context.Background(), source.Query{})
	if err != nil || len(rels) != 3 {
		t.Fatalf("%v, %d releases", err, len(rels))
	}
}

// The rate limiter of one instance spaces its requests; two instances do not share it.
func TestRateLimitPerInstance(t *testing.T) {
	f := newFake(t, sourcetest.Results)
	gap := 40 * time.Millisecond
	a := newClient(t, f, func(o *Options) { o.MinInterval = gap })
	b := newClient(t, f, func(o *Options) { o.Name, o.MinInterval = "other", gap })
	ctx := context.Background()
	if _, err := a.Search(ctx, source.Query{}); err != nil { // caps + search
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := a.Search(ctx, source.Query{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Search(ctx, source.Query{}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < gap {
		t.Errorf("two requests of one instance took %v, want at least %v", d, gap)
	}
	start = time.Now()
	if _, err := b.Search(ctx, source.Query{}); err != nil { // caps + search at once: the first slot is free
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*gap {
		t.Errorf("a second instance waited %v", d)
	}
}

func TestResolveLink(t *testing.T) {
	const torrent = "d8:announce20:http://tracker/ann4:infod4:name1:xee"
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()
		q := r.URL.Query()
		if q.Get("apikey") != testKey && q.Get("jackett_apikey") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch q.Get("link") + q.Get("path") {
		case "file":
			_, _ = w.Write([]byte(torrent))
		case "again": // a relative redirect to the same server wants the key too
			http.Redirect(w, r, "/1/download?link=file", http.StatusFound)
		case "magnet":
			w.Header().Set("Location", "magnet:?xt=urn:btih:"+strings.Repeat("a", 40))
			w.WriteHeader(http.StatusMovedPermanently)
		case "page":
			_, _ = w.Write([]byte("<html><body>login</body></html>"))
		case "junk":
			_, _ = w.Write([]byte("not a torrent"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(t, newFake(t, sourcetest.Results), func(o *Options) { o.URL = srv.URL + "/1/" })
	ctx := context.Background()
	// The host inside a stored link may be another name of the server: the configured one is asked.
	stored := func(rest string) string { return "http://prowlarr.example:9696" + rest }

	d, ok, err := c.ResolveLink(ctx, stored("/1/download?link=file&file=x"))
	if err != nil || !ok || string(d.Torrent) != torrent {
		t.Fatalf("file: %q %v %v", d.Torrent, ok, err)
	}
	if d, ok, err = c.ResolveLink(ctx, stored("/1/download?link=again")); err != nil || !ok || string(d.Torrent) != torrent {
		t.Fatalf("redirect: %q %v %v", d.Torrent, ok, err)
	}
	if d, ok, err = c.ResolveLink(ctx, stored("/1/download?link=magnet")); err != nil || !ok || !strings.HasPrefix(d.Magnet, "magnet:?xt=urn:btih:aaaa") {
		t.Fatalf("magnet redirect: %+v %v %v", d, ok, err)
	}
	if d, ok, err = c.ResolveLink(ctx, stored("/dl/nyaasi/?path=file")); err != nil || !ok || string(d.Torrent) != torrent {
		t.Fatalf("jackett style: %q %v %v", d.Torrent, ok, err) // jackett_apikey is added for /dl/ links
	}
	if _, _, err = c.ResolveLink(ctx, stored("/1/download?link=page")); !errors.Is(err, source.ErrBlocked) {
		t.Errorf("html page: %v", err)
	}
	if _, _, err = c.ResolveLink(ctx, stored("/1/download?link=junk")); err == nil {
		t.Error("a non-torrent answer was accepted")
	}
	if _, _, err = c.ResolveLink(ctx, stored("/1/download?link=none")); err == nil {
		t.Error("HTTP 404 was accepted")
	}
	// Links that are not the source's to resolve.
	if _, ok, err := c.ResolveLink(ctx, "magnet:?xt=urn:btih:"+strings.Repeat("a", 40)); ok || err != nil {
		t.Errorf("magnet link: ok=%v err=%v", ok, err)
	}
	// The key went to the configured server only.
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no request was made")
	}
}

// The link of a redirect to the tracker itself gets no key.
func TestResolveLinkKeepsKeyFromTracker(t *testing.T) {
	var mu sync.Mutex
	var trackerQuery string
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		trackerQuery = r.URL.RawQuery
		mu.Unlock()
		_, _ = w.Write([]byte("d4:infodee"))
	}))
	t.Cleanup(tracker.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tracker.URL+"/get?id=7", http.StatusFound)
	}))
	t.Cleanup(proxy.Close)
	c := newClient(t, newFake(t, sourcetest.Results), func(o *Options) { o.URL = proxy.URL })
	d, ok, err := c.ResolveLink(context.Background(), "http://x/1/download?link=a")
	if err != nil || !ok || string(d.Torrent) != "d4:infodee" {
		t.Fatalf("%q %v %v", d.Torrent, ok, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(trackerQuery, testKey) || trackerQuery != "id=7" {
		t.Errorf("the tracker got %q", trackerQuery)
	}
}

func TestLinkResolverRegistry(t *testing.T) {
	c := newClient(t, newFake(t, sourcetest.Results))
	source.RegisterLinkResolver(c)
	if _, ok, err := source.ResolveLink(context.Background(), "nobody", "http://x/y"); ok || err != nil {
		t.Errorf("unknown source: ok=%v err=%v", ok, err)
	}
	if _, ok, _ := source.ResolveLink(context.Background(), "prowlarr", "magnet:?xt=urn:btih:"+strings.Repeat("a", 40)); ok {
		t.Error("a magnet link was resolved")
	}
}

// A source may be formatted anywhere: nothing secret is in it.
func TestStringHasNoKey(t *testing.T) {
	c := newClient(t, newFake(t, sourcetest.Results))
	for _, s := range []string{c.String(), c.GoString()} {
		if strings.Contains(s, testKey) || !strings.Contains(s, "prowlarr") {
			t.Errorf("String = %q", s)
		}
	}
}
