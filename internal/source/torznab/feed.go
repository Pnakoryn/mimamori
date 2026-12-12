// SPDX-License-Identifier: GPL-3.0-or-later

package torznab

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/source"
)

// feed is a Torznab search answer: RSS 2.0 with `torznab:attr` elements per item, as
// Prowlarr and Jackett write it (see testdata/README.md). Newznab's `newznab:attr` is read
// the same way: the element name is matched without its namespace.
type feed struct {
	XMLName xml.Name `xml:"rss"`
	Items   []item   `xml:"channel>item"`
}

type item struct {
	Title     string      `xml:"title"`
	GUID      string      `xml:"guid"`
	Link      string      `xml:"link"`
	Comments  string      `xml:"comments"`
	PubDate   string      `xml:"pubDate"`
	Size      string      `xml:"size"`
	Grabs     string      `xml:"grabs"`
	Enclosure enclosure   `xml:"enclosure"`
	Attrs     []attribute `xml:"attr"`
}

type enclosure struct {
	URL    string `xml:"url,attr"`
	Length string `xml:"length,attr"`
}

type attribute struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

// errorDoc is the `<error code="100" description="..."/>` answer of a failed request.
type errorDoc struct {
	XMLName     xml.Name `xml:"error"`
	Code        int      `xml:"code,attr"`
	Description string   `xml:"description,attr"`
}

// answerError turns an `<error>` answer into an error: codes 100 to 199 are account and
// key problems (provider.ErrUnauthorized), the others are the indexer's own complaint. It
// returns nil when body is not an error document.
func answerError(name string, body []byte, redact func(string) string) error {
	var e errorDoc
	if xml.Unmarshal(body, &e) != nil || e.XMLName.Local != "error" {
		return nil //nolint:nilerr // not an error document: the caller parses it as a feed
	}
	desc := redact(strings.TrimSpace(e.Description))
	if e.Code >= 100 && e.Code < 200 {
		return provider.Unauthorized(fmt.Sprintf("torznab %s: %s (code %d)", name, desc, e.Code))
	}
	return fmt.Errorf("torznab %s: indexer error %d: %s", name, e.Code, desc)
}

// parseFeed decodes a search answer. Items without a title, or without an info hash (the
// infohash attribute, else the magnet link's), are skipped: they cannot be deduplicated or
// archived. The release's Link is the magnet link when the indexer gives one, else the
// download link with the credential removed (see stripKey); ViewURL is the details page.
func parseFeed(name string, body []byte, key string) ([]source.Release, error) {
	var f feed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("torznab %s: parse answer: %w", name, err)
	}
	out := make([]source.Release, 0, len(f.Items))
	byHash := map[string]int{}
	for _, it := range f.Items {
		title := strings.TrimSpace(it.Title)
		attrs := map[string]string{}
		var cats []string
		for _, a := range it.Attrs {
			k := strings.ToLower(strings.TrimSpace(a.Name))
			if k == "category" {
				cats = append(cats, strings.TrimSpace(a.Value))
				continue
			}
			if _, dup := attrs[k]; !dup {
				attrs[k] = strings.TrimSpace(a.Value)
			}
		}
		magnet := attrs["magneturl"]
		if !strings.HasPrefix(strings.ToLower(magnet), "magnet:") {
			magnet = ""
		}
		hash := source.NormalizeHash(attrs["infohash"])
		if hash == "" {
			hash = source.MagnetHash(magnet)
		}
		if hash == "" {
			for _, l := range []string{it.Link, it.Enclosure.URL, it.GUID} {
				if hash = source.MagnetHash(strings.TrimSpace(l)); hash != "" {
					magnet = strings.TrimSpace(l)
					break
				}
			}
		}
		if hash == "" || title == "" {
			continue
		}
		r := source.Release{Source: name, InfoHash: hash, Title: title}
		switch {
		case magnet != "":
			r.Link = magnet
		case isHTTP(it.Enclosure.URL):
			r.Link = stripKey(strings.TrimSpace(it.Enclosure.URL), key)
		case isHTTP(it.Link):
			r.Link = stripKey(strings.TrimSpace(it.Link), key)
		}
		switch {
		case isHTTP(it.Comments):
			r.ViewURL = stripKey(strings.TrimSpace(it.Comments), key)
		case isHTTP(it.GUID) && strings.TrimSpace(it.GUID) != strings.TrimSpace(it.Link):
			r.ViewURL = stripKey(strings.TrimSpace(it.GUID), key)
		}
		if r.Link == "" && r.ViewURL == "" {
			continue
		}
		if len(cats) > 0 {
			r.Category = cats[0]
		}
		r.Size = firstInt(attrs["size"], it.Size, it.Enclosure.Length)
		r.Seeders = firstCount(attrs["seeders"])
		r.Leechers = firstCount(attrs["leechers"])
		if _, ok := attrs["leechers"]; !ok {
			if peers := firstCount(attrs["peers"]); peers > r.Seeders {
				r.Leechers = peers - r.Seeders
			}
		}
		r.Downloads = firstCount(attrs["grabs"], it.Grabs)
		r.PubDate = parseDate(it.PubDate)
		if i, dup := byHash[hash]; dup { // the same torrent twice in one answer: keep the better seeded
			if r.Seeders > out[i].Seeders {
				out[i] = r
			}
			continue
		}
		byHash[hash] = len(out)
		out = append(out, r)
	}
	return out, nil
}

// keyParams are the query parameters that carry the API key in a link: Prowlarr's download
// proxy uses apikey, Jackett's jackett_apikey.
var keyParams = map[string]bool{"apikey": true, "jackett_apikey": true, "api_key": true}

// stripKey removes the API key from a URL that is stored or shown: the parameters of
// keyParams, and any other occurrence of the key's value. Magnet links are returned as they
// are.
func stripKey(raw, key string) string {
	if raw == "" || strings.HasPrefix(strings.ToLower(raw), "magnet:") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return redactValue(raw, key)
	}
	u.User = nil
	if u.RawQuery != "" {
		var keep []string
		for _, kv := range strings.Split(u.RawQuery, "&") {
			k, _, _ := strings.Cut(kv, "=")
			if dk, err := url.QueryUnescape(k); err == nil {
				k = dk
			}
			if !keyParams[strings.ToLower(k)] {
				keep = append(keep, kv)
			}
		}
		u.RawQuery = strings.Join(keep, "&")
	}
	return redactValue(u.String(), key)
}

func redactValue(s, key string) string {
	if len(key) >= 4 {
		s = strings.ReplaceAll(s, key, "")
		s = strings.ReplaceAll(s, url.QueryEscape(key), "")
	}
	return s
}

func isHTTP(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// firstInt parses the first value that is a non-negative integer; 0 if none is.
func firstInt(vals ...string) int64 {
	for _, v := range vals {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

// firstCount is firstInt for counts (seeders, leechers, peers, grabs) as an int.
func firstCount(vals ...string) int {
	for _, v := range vals {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

func parseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "Mon, 2 Jan 2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// capsDoc is the `t=caps` answer.
type capsDoc struct {
	XMLName xml.Name `xml:"caps"`
	Server  struct {
		Title string `xml:"title,attr"`
	} `xml:"server"`
	Limits struct {
		Max     int `xml:"max,attr"`
		Default int `xml:"default,attr"`
	} `xml:"limits"`
	Searching struct {
		Search mode `xml:"search"`
		TV     mode `xml:"tv-search"`
	} `xml:"searching"`
	Categories []category `xml:"categories>category"`
}

type mode struct {
	Available string `xml:"available,attr"`
	Params    string `xml:"supportedParams,attr"`
}

type category struct {
	ID   int        `xml:"id,attr"`
	Name string     `xml:"name,attr"`
	Sub  []category `xml:"subcat"`
}

// Caps is what an indexer's `t=caps` answer says, reduced to what the adapter uses.
type Caps struct {
	// Server is the indexer's own name for itself (Prowlarr, Jackett, an indexer's title).
	Server string
	// Text: `t=search` takes q. TVSearch: `t=tvsearch` exists; Season and Episode: it takes them.
	Text, TVSearch, Season, Episode bool
	// Anime are the ids of the anime categories (5070 TV/Anime, or the indexer's own).
	Anime []int
	// Max is the most results a request may ask for (0: not said).
	Max int
}

func (m mode) has(param string) bool {
	if !strings.EqualFold(strings.TrimSpace(m.Available), "yes") {
		return false
	}
	if strings.TrimSpace(m.Params) == "" {
		return param == "q" // "available" without a list: text search only
	}
	for _, p := range strings.Split(m.Params, ",") {
		if strings.EqualFold(strings.TrimSpace(p), param) {
			return true
		}
	}
	return false
}

// parseCaps decodes a `t=caps` answer.
func parseCaps(name string, body []byte) (Caps, error) {
	var d capsDoc
	if err := xml.Unmarshal(body, &d); err != nil {
		return Caps{}, fmt.Errorf("torznab %s: parse capabilities: %w", name, err)
	}
	if d.XMLName.Local != "caps" {
		return Caps{}, errors.New("torznab " + name + ": not a capabilities document")
	}
	c := Caps{
		Server: d.Server.Title, Max: d.Limits.Max,
		Text:     d.Searching.Search.has("q"),
		TVSearch: strings.EqualFold(strings.TrimSpace(d.Searching.TV.Available), "yes"),
		Season:   d.Searching.TV.has("season"),
		Episode:  d.Searching.TV.has("ep"),
	}
	var walk func(cs []category)
	walk = func(cs []category) {
		for _, cat := range cs {
			if strings.Contains(strings.ToLower(cat.Name), "anime") && cat.ID > 0 {
				c.Anime = append(c.Anime, cat.ID)
			}
			walk(cat.Sub)
		}
	}
	walk(d.Categories)
	return c, nil
}
