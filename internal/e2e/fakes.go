// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"crypto/sha1" //nolint:gosec // info hashes are SHA-1
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// resultCap is how many items nyaa's RSS returns at most.
const resultCap = 75

// feedItem is a Feed with its derived fields.
type feedItem struct {
	Feed
	hash string
	user string
	size int64
}

var groupRE = regexp.MustCompile(`^\[([^\]]+)\]`)

func newFeedItem(f Feed) feedItem {
	it := feedItem{Feed: f, hash: strings.ToLower(f.Hash)}
	if it.hash == "" {
		sum := sha1.Sum([]byte(f.Title)) //nolint:gosec // see import
		it.hash = hex.EncodeToString(sum[:])
	}
	if m := groupRE.FindStringSubmatch(f.Title); m != nil {
		it.user = m[1]
	}
	it.size = int64(f.SizeMB) << 20
	if it.size == 0 {
		it.size = 700 << 20
	}
	return it
}

// expandFeeds turns a feed with To set into one item per number From..To.
func expandFeeds(fs []Feed) []feedItem {
	var out []feedItem
	for _, f := range fs {
		if f.To == 0 {
			out = append(out, newFeedItem(f))
			continue
		}
		for n := f.From; n <= f.To; n++ {
			g := f
			g.Title = fmt.Sprintf(f.Title, n)
			g.Hash = ""
			out = append(out, newFeedItem(g))
		}
	}
	return out
}

// world is the state of the fake services. They are httptest servers on the loopback
// interface, so a scenario needs no network.
type world struct {
	stash     string // where the unmounted library is kept (step unmount_library)
	mu        sync.Mutex
	catalog   map[int]map[string]any
	list      []ListEntry
	mal       []MALEntry
	malDown   bool
	kitsu     []KitsuEntry
	kitsuDown bool
	lookups   int // IDs looked up at the fake AniList in this step
	feeds     []feedItem
	torrents  []Torrent

	adds           []string // titles of the torrents added in this step
	removes        int
	qbitReqs       int
	nyaaReqs       int
	toshoReqs      int
	tosho          []feedItem
	nyaaBlocked    bool
	toshoDown      bool
	subspleaseDown bool
	subspleaseReqs int
	subsplease     []feedItem
	torznab        []feedItem
	torznabDown    bool
	torznabReqs    int
	qbitDown       bool
	nyaaDown       bool
	aniListDown    bool

	nyaaURL       string
	toshoURL      string
	subspleaseURL string
	malURL        string
	torznabURL    string
}

// torznabKey is the API key of the fake Torznab indexer.
const torznabKey = "e2e-torznab-key-7f3a"

func (w *world) resetStep() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.adds, w.removes, w.qbitReqs, w.nyaaReqs, w.toshoReqs, w.lookups = nil, 0, 0, 0, 0, 0
	w.subspleaseReqs, w.torznabReqs = 0, 0
}

// startServers starts the fake AniList, nyaa and qBittorrent servers and returns their URLs.
func (w *world) startServers(t *testing.T) (aniList, nyaa, qbit string) {
	t.Helper()
	al := httptest.NewServer(http.HandlerFunc(w.serveAniList))
	ny := httptest.NewServer(http.HandlerFunc(w.serveNyaa))
	qb := httptest.NewServer(http.HandlerFunc(w.serveQbit))
	ts := httptest.NewServer(http.HandlerFunc(w.serveTosho))
	ss := httptest.NewServer(http.HandlerFunc(w.serveSubsplease))
	ml := httptest.NewServer(http.HandlerFunc(w.serveMAL))
	tz := httptest.NewServer(http.HandlerFunc(w.serveTorznab))
	t.Cleanup(func() {
		al.Close()
		ny.Close()
		qb.Close()
		ts.Close()
		ss.Close()
		tz.Close()
		ml.Close()
	})
	w.malURL = ml.URL
	w.nyaaURL, w.toshoURL = ny.URL, ts.URL
	w.subspleaseURL, w.torznabURL = ss.URL, tz.URL
	return al.URL, ny.URL, qb.URL
}

func (w *world) serveAniList(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.aniListDown {
		http.Error(rw, "down", http.StatusBadGateway)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if strings.Contains(string(body), "Viewer") {
		_, _ = io.WriteString(rw, `{"data":{"Viewer":{"id":7,"name":"e2e"}}}`)
		return
	}
	if out, ok := w.serveLookup(body); ok {
		_, _ = rw.Write(out)
		return
	}
	var entries []any
	for _, e := range w.list {
		media := map[string]any{}
		for k, v := range w.catalog[e.ID] {
			media[k] = v
		}
		if e.Airing != "" {
			media["status"] = e.Airing
		}
		if e.Episodes != nil {
			media["episodes"] = *e.Episodes
		}
		if e.NextEpisode != nil {
			at := int64(1790000000)
			if !e.NextAiringAt.IsZero() {
				at = e.NextAiringAt.Unix()
			}
			media["nextAiringEpisode"] = map[string]any{"episode": *e.NextEpisode, "airingAt": at}
		}
		if len(e.Synonyms) > 0 {
			media["synonyms"] = e.Synonyms
		}
		status := e.Status
		if status == "" {
			status = "CURRENT"
		}
		entries = append(entries, map[string]any{"status": status, "progress": e.Progress, "media": media})
	}
	out, _ := json.Marshal(map[string]any{"data": map[string]any{"MediaListCollection": map[string]any{
		"hasNextChunk": false, "lists": []any{map[string]any{"entries": entries}}}}})
	_, _ = rw.Write(out)
}

var nonAlnum = regexp.MustCompile(`[^\p{L}\p{N}]+`)

func squash(s string) string {
	return " " + strings.TrimSpace(nonAlnum.ReplaceAllString(strings.ToLower(s), " ")) + " "
}

func (w *world) serveNyaa(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.URL.Path != "/" { // anime-relations and the like: not served
		http.NotFound(rw, r)
		return
	}
	w.nyaaReqs++
	if w.nyaaDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	if w.nyaaBlocked {
		rw.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(rw, "<!DOCTYPE html><html><head><title>DDoS-Guard</title></head><body>Checking your browser</body></html>")
		return
	}
	q, user := r.URL.Query().Get("q"), r.URL.Query().Get("u")
	words := strings.Fields(squash(q))
	var b strings.Builder
	b.WriteString(`<rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa" version="2.0"><channel><title>Nyaa</title>`)
	n := 0
	for i, it := range w.feeds {
		hay := squash(it.Title)
		ok := user == "" || strings.EqualFold(user, it.user)
		for _, word := range words {
			ok = ok && strings.Contains(hay, " "+word) // a prefix of a word, like nyaa's search
		}
		if !ok {
			continue
		}
		if n++; n > resultCap {
			break
		}
		seeders := 50
		if it.Seeders != nil {
			seeders = *it.Seeders
		}
		pub := time.Date(2026, 10, 12, 17, 0, 0, 0, time.UTC)
		if !it.Pub.IsZero() {
			pub = it.Pub
		}
		trusted, remake := "Yes", "No"
		if it.Trusted != nil && !*it.Trusted {
			trusted = "No"
		}
		if it.Remake {
			remake = "Yes"
		}
		fmt.Fprintf(&b, `<item><title>%s</title><link>%s/download/%s.torrent</link>
<guid isPermaLink="true">%s/view/%d</guid><pubDate>%s</pubDate>
<nyaa:seeders>%d</nyaa:seeders><nyaa:leechers>1</nyaa:leechers><nyaa:downloads>100</nyaa:downloads>
<nyaa:infoHash>%s</nyaa:infoHash><nyaa:categoryId>1_2</nyaa:categoryId><nyaa:size>%d MiB</nyaa:size>
<nyaa:trusted>%s</nyaa:trusted><nyaa:remake>%s</nyaa:remake></item>`,
			html.EscapeString(it.Title), w.nyaaURL, it.hash, w.nyaaURL, 1000+i,
			pub.Format(time.RFC1123Z),
			seeders, it.hash, it.size>>20, trusted, remake)
	}
	b.WriteString(`</channel></rss>`)
	rw.Header().Set("Content-Type", "application/rss+xml")
	_, _ = io.WriteString(rw, b.String())
}

// serveTosho answers AnimeTosho's JSON feed (/json?q=...) from the tosho releases.
func (w *world) serveTosho(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.URL.Path != "/feed/json" {
		http.NotFound(rw, r)
		return
	}
	w.toshoReqs++
	if w.toshoDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	words := strings.Fields(squash(r.URL.Query().Get("q")))
	out := []map[string]any{}
	for i, it := range w.tosho {
		hay := squash(it.Title)
		ok := true
		for _, word := range words {
			ok = ok && strings.Contains(hay, " "+word)
		}
		if !ok {
			continue
		}
		if len(out) >= resultCap {
			break
		}
		seeders := 50
		if it.Seeders != nil {
			seeders = *it.Seeders
		}
		out = append(out, map[string]any{
			"id": 5000 + i, "title": it.Title, "link": fmt.Sprintf("%s/view/%d", w.toshoURL, 5000+i),
			"timestamp": time.Date(2026, 10, 12, 17, 0, 0, 0, time.UTC).Unix(), "status": "complete",
			"nyaa_id": 1000 + i, "torrent_url": w.toshoURL + "/storage/torrent/" + it.hash + ".torrent",
			"info_hash": strings.ToUpper(it.hash), "seeders": seeders, "leechers": 1, "torrent_download_count": 10,
			"total_size": it.size, "num_files": 1,
		})
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(out)
}

func (w *world) serveQbit(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.qbitReqs++
	if w.qbitDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(rw, &http.Cookie{Name: "SID", Value: "s"}) //nolint:gosec // G124: fake qBittorrent session cookie over plain HTTP in tests
		_, _ = io.WriteString(rw, "Ok.")
	case "/api/v2/torrents/info":
		tag := r.URL.Query().Get("tag")
		out := []map[string]any{}
		for _, t := range w.torrents {
			if tag != "" && !slices.Contains(t.Tags, tag) {
				continue
			}
			state := t.State
			if state == "" {
				state = "downloading"
			}
			out = append(out, map[string]any{"hash": t.Hash, "name": t.Name, "state": state,
				"progress": t.Progress, "save_path": t.SavePath, "num_seeds": t.Seeds,
				"eta": 8640000, "tags": strings.Join(t.Tags, ", ")})
		}
		_ = json.NewEncoder(rw).Encode(out)
	case "/api/v2/torrents/categories":
		_, _ = io.WriteString(rw, `{"anime":{"name":"anime","savePath":""}}`)
	case "/api/v2/torrents/add":
		w.add(rw, r)
	case "/api/v2/torrents/delete":
		_ = r.ParseForm()
		for _, h := range strings.Split(r.PostForm.Get("hashes"), "|") {
			for i, t := range w.torrents {
				if strings.EqualFold(t.Hash, h) {
					w.torrents = append(w.torrents[:i], w.torrents[i+1:]...)
					w.removes++
					break
				}
			}
		}
		_, _ = io.WriteString(rw, "Ok.")
	default:
		_, _ = io.WriteString(rw, "Ok.")
	}
}

// add handles a multipart torrents/add: the torrent is looked up by its link among the
// feeds and starts downloading.
func (w *world) add(rw http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // G120: fake API for tests, form bounded to 1 MiB in memory
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	link := r.FormValue("urls")
	hash := strings.TrimSuffix(path.Base(link), ".torrent")
	if rest, ok := strings.CutPrefix(link, "magnet:?xt=urn:btih:"); ok {
		hash, _, _ = strings.Cut(rest, "&")
	}
	if f, _, err := r.FormFile("torrents"); err == nil { // an uploaded .torrent: the fake ones name their hash
		b, _ := io.ReadAll(f)
		_ = f.Close()
		if m := fakeHashRE.FindSubmatch(b); m != nil {
			hash = string(m[1])
		}
	}
	hash = strings.ToLower(hash)
	name := hash
	for _, it := range slices.Concat(w.feeds, w.tosho, w.subsplease, w.torznab) {
		if it.hash == hash {
			name = it.Title
		}
	}
	w.adds = append(w.adds, name)
	var tags []string
	for _, t := range strings.Split(r.FormValue("tags"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	w.torrents = append(w.torrents, Torrent{Hash: hash, Name: name, State: "downloading", Seeds: 3,
		Tags: tags, SavePath: r.FormValue("savepath")})
	_, _ = io.WriteString(rw, "Ok.")
}

// writeLibrary creates empty files below root.
func writeLibrary(t *testing.T, root string, files []string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// serveSubsplease answers SubsPlease's torrent RSS feed (/rss/?t&r=1080) from the subsplease
// releases: newest 50, guid the base32 info hash, size as "1.35 GiB", no seeders. The link is
// the fake nyaa's torrent URL (the real one is nyaa.si/view/<id>/torrent).
func (w *world) serveSubsplease(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.URL.Path != "/rss/" {
		http.NotFound(rw, r)
		return
	}
	w.subspleaseReqs++
	if w.subspleaseDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	var b strings.Builder
	b.WriteString(`<rss version="2.0" xmlns:subsplease="https://subsplease.org/rss"><channel><title>SubsPlease RSS</title>`)
	for i, it := range w.subsplease {
		if i >= 50 {
			break
		}
		raw, _ := hex.DecodeString(it.hash)
		pub := time.Date(2026, 10, 12, 17, 0, 0, 0, time.UTC)
		if !it.Pub.IsZero() {
			pub = it.Pub
		}
		fmt.Fprintf(&b, `<item><title>%s</title><link>%s/download/%s.torrent</link><guid isPermaLink="false">%s</guid><pubDate>%s</pubDate>`+
			`<subsplease:size>%.2f MiB</subsplease:size></item>`,
			html.EscapeString(it.Title), w.nyaaURL, it.hash, base32.StdEncoding.EncodeToString(raw),
			pub.Format(time.RFC1123Z), float64(it.size)/(1<<20))
	}
	b.WriteString(`</channel></rss>`)
	rw.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(rw, b.String())
}

// fakeHashRE finds the info hash in the fake torrent files the Torznab download proxy serves.
var fakeHashRE = regexp.MustCompile(`fake-hash40:([0-9a-f]{40})`)

// serveTorznab answers a Prowlarr-style Torznab endpoint (/1/api): t=caps, and t=search or
// t=tvsearch from the torznab releases (all of them without q, the ones that contain every word
// of q otherwise), and the download proxy /1/download for releases without a magnet link. Every
// request needs the API key; a wrong one gets Jackett's HTTP 200 error document.
func (w *world) serveTorznab(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	q := r.URL.Query()
	if w.torznabDown {
		http.Error(rw, "down", http.StatusServiceUnavailable)
		return
	}
	if q.Get("apikey") != torznabKey {
		rw.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(rw, `<error code="100" description="Incorrect user credentials"/>`)
		return
	}
	switch r.URL.Path {
	case "/1/download":
		_, _ = io.WriteString(rw, "d9:fake-hash40:"+q.Get("link")+"e") //nolint:gosec // G705: fake torrent download for tests, not HTML
		return
	case "/1/api":
	default:
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("Content-Type", "application/xml")
	if q.Get("t") == "caps" {
		_, _ = io.WriteString(rw, `<?xml version="1.0" encoding="UTF-8"?><caps><server title="Prowlarr"/><limits max="100" default="100"/>`+
			`<searching><search available="yes" supportedParams="q"/><tv-search available="yes" supportedParams="q,season,ep"/></searching>`+
			`<categories><category id="5000" name="TV"><subcat id="5070" name="TV/Anime"/></category></categories></caps>`)
		return
	}
	w.torznabReqs++
	words := strings.Fields(squash(q.Get("q")))
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel><title>Prowlarr</title>`)
	n := 0
	for i, it := range w.torznab {
		hay := squash(it.Title)
		ok := true
		for _, word := range words {
			ok = ok && strings.Contains(hay, " "+word)
		}
		if !ok {
			continue
		}
		if n++; n > 100 {
			break
		}
		seeders := 20
		if it.Seeders != nil {
			seeders = *it.Seeders
		}
		pub := time.Date(2026, 10, 12, 17, 0, 0, 0, time.UTC)
		if !it.Pub.IsZero() {
			pub = it.Pub
		}
		proxy := fmt.Sprintf("%s/1/download?apikey=%s&amp;link=%s", w.torznabURL, torznabKey, it.hash)
		magnet := ""
		if !it.Private {
			magnet = fmt.Sprintf(`<torznab:attr name="magneturl" value="magnet:?xt=urn:btih:%s"/>`, it.hash)
		}
		fmt.Fprintf(&b, `<item><title>%s</title><guid>https://tracker.example/view/%d</guid><comments>https://tracker.example/view/%d</comments>`+
			`<pubDate>%s</pubDate><size>%d</size><link>%s</link><enclosure url="%s" length="%d" type="application/x-bittorrent"/>`+
			`<torznab:attr name="category" value="5070"/><torznab:attr name="seeders" value="%d"/><torznab:attr name="peers" value="%d"/>`+
			`<torznab:attr name="infohash" value="%s"/>%s</item>`,
			html.EscapeString(it.Title), 3000+i, 3000+i, pub.Format(time.RFC1123Z), it.size, proxy, proxy, it.size,
			seeders, seeders+1, strings.ToUpper(it.hash), magnet)
	}
	b.WriteString(`</channel></rss>`)
	_, _ = io.WriteString(rw, b.String())
}
