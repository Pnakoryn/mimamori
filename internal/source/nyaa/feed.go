// SPDX-License-Identifier: GPL-3.0-or-later

package nyaa

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
)

type rssFeed struct {
	Items []rssItem `xml:"channel>item"`
}

type rssItem struct {
	Title      string `xml:"title"`
	Link       string `xml:"link"`
	GUID       string `xml:"guid"`
	PubDate    string `xml:"pubDate"`
	Seeders    string `xml:"https://nyaa.si/xmlns/nyaa seeders"`
	Leechers   string `xml:"https://nyaa.si/xmlns/nyaa leechers"`
	Downloads  string `xml:"https://nyaa.si/xmlns/nyaa downloads"`
	InfoHash   string `xml:"https://nyaa.si/xmlns/nyaa infoHash"`
	CategoryID string `xml:"https://nyaa.si/xmlns/nyaa categoryId"`
	Size       string `xml:"https://nyaa.si/xmlns/nyaa size"`
	Trusted    string `xml:"https://nyaa.si/xmlns/nyaa trusted"`
	Remake     string `xml:"https://nyaa.si/xmlns/nyaa remake"`
}

// parseFeed decodes a nyaa RSS document. Items without an info hash are skipped
// (they cannot be keyed or added by hash).
func parseFeed(body []byte) ([]source.Release, error) {
	var f rssFeed
	if err := xml.NewDecoder(bytes.NewReader(body)).Decode(&f); err != nil {
		return nil, fmt.Errorf("nyaa: parse feed: %w", err)
	}
	out := make([]source.Release, 0, len(f.Items))
	for _, it := range f.Items {
		hash := strings.ToLower(strings.TrimSpace(it.InfoHash))
		if hash == "" {
			continue
		}
		out = append(out, source.Release{
			Source:    sourceName,
			InfoHash:  hash,
			Title:     strings.TrimSpace(it.Title),
			Link:      strings.TrimSpace(it.Link),
			ViewURL:   strings.TrimSpace(it.GUID),
			Category:  strings.TrimSpace(it.CategoryID),
			Size:      source.ParseSize(it.Size),
			Seeders:   atoi(it.Seeders),
			Leechers:  atoi(it.Leechers),
			Downloads: atoi(it.Downloads),
			Trusted:   strings.EqualFold(strings.TrimSpace(it.Trusted), "yes"),
			Remake:    strings.EqualFold(strings.TrimSpace(it.Remake), "yes"),
			PubDate:   parseDate(it.PubDate),
		})
	}
	return out, nil
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

var dateLayouts = []string{time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700"}

func parseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
