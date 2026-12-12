// SPDX-License-Identifier: GPL-3.0-or-later

package subsplease

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
)

// feed is SubsPlease's RSS 2.0 feed (recorded 2026-10-24, see testdata/README.md).
type feed struct {
	Items []item `xml:"channel>item"`
}

type item struct {
	Title   string `xml:"title"`
	Link    string `xml:"link"`
	GUID    string `xml:"guid"`
	PubDate string `xml:"pubDate"`
	Size    string `xml:"https://subsplease.org/rss size"`
}

// parseFeed decodes the feed. The guid is the info hash in base32 (the magnet variant
// carries it as btih too); items without a usable hash or link are skipped, as they cannot
// be keyed or added. The torrent variant's link is the .torrent file on nyaa.si, whose page
// is the same URL without the trailing /torrent.
func parseFeed(body []byte) ([]source.Release, error) {
	var f feed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("subsplease: parse feed: %w", err)
	}
	out := make([]source.Release, 0, len(f.Items))
	seen := map[string]bool{}
	for _, it := range f.Items {
		link := strings.TrimSpace(it.Link)
		hash := source.NormalizeHash(it.GUID)
		if hash == "" {
			hash = source.MagnetHash(link)
		}
		title := strings.TrimSpace(it.Title)
		if hash == "" || title == "" || seen[hash] {
			continue
		}
		r := source.Release{Source: sourceName, InfoHash: hash, Title: title, Size: source.ParseSize(it.Size)}
		switch {
		case strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://"):
			r.Link = link
			if page, ok := strings.CutSuffix(link, "/torrent"); ok {
				r.ViewURL = page
			}
		case strings.HasPrefix(link, "magnet:"):
			r.Link = link
		default:
			continue
		}
		if t, err := time.Parse(time.RFC1123Z, strings.TrimSpace(it.PubDate)); err == nil {
			r.PubDate = t.UTC()
		}
		seen[hash] = true
		out = append(out, r)
	}
	return out, nil
}
