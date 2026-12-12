// SPDX-License-Identifier: GPL-3.0-or-later

package animetosho

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/source"
)

// entry is one item of AnimeTosho's JSON feed (animetosho.org/json). Only the fields
// the planner needs are decoded.
type entry struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Link      string `json:"link"`
	Timestamp int64  `json:"timestamp"`
	NyaaID    int64  `json:"nyaa_id"`
	NyaaSub   string `json:"nyaa_subdom"`
	Torrent   string `json:"torrent_url"`
	InfoHash  string `json:"info_hash"`
	Magnet    string `json:"magnet_uri"`
	Seeders   int    `json:"seeders"`
	Leechers  int    `json:"leechers"`
	Downloads int    `json:"torrent_downloaded_count"`
	TotalSize int64  `json:"total_size"`
}

// parseFeed decodes the JSON feed. Entries without an info hash are skipped (they
// cannot be keyed or added by hash). The feed answers an unmatched search with [] and
// reports problems as an object with an "error" field.
func parseFeed(body []byte, nyaaBase string) ([]source.Release, error) {
	var entries []entry
	if err := json.Unmarshal(body, &entries); err != nil {
		var e struct {
			Error any `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != nil {
			return nil, fmt.Errorf("animetosho: feed error: %v", e.Error)
		}
		return nil, fmt.Errorf("animetosho: parse feed: %w", err)
	}
	out := make([]source.Release, 0, len(entries))
	for _, e := range entries {
		hash := strings.ToLower(strings.TrimSpace(e.InfoHash))
		if len(hash) != 40 {
			continue
		}
		r := source.Release{
			Source:    sourceName,
			InfoHash:  hash,
			Title:     strings.TrimSpace(e.Title),
			Link:      strings.TrimSpace(e.Torrent),
			ViewURL:   strings.TrimSpace(e.Link),
			Size:      e.TotalSize,
			Seeders:   max(e.Seeders, 0),
			Leechers:  max(e.Leechers, 0),
			Downloads: max(e.Downloads, 0),
		}
		if e.NyaaID > 0 {
			r.ViewURL = nyaaBase + "/view/" + strconv.FormatInt(e.NyaaID, 10)
		}
		if r.Link == "" && e.Magnet != "" {
			r.Link = e.Magnet
		}
		if e.Timestamp > 0 {
			r.PubDate = time.Unix(e.Timestamp, 0).UTC()
		}
		out = append(out, r)
	}
	return out, nil
}
