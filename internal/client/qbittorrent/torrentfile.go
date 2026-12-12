// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
)

// maxTorrentFile bounds a .torrent file we fetch to upload it ourselves.
const maxTorrentFile = 10 << 20

// InfoHash returns the lower-case hex v1 info hash of a .torrent file; it refuses a body
// nested deeper than torrentfile.MaxDepth.
func InfoHash(file []byte) (string, error) { return torrentfile.InfoHash(file) }

// magnetHash returns the lower-case hex v1 info hash of a magnet link (hex or base32 btih).
func magnetHash(magnet string) (string, error) {
	u, err := url.Parse(magnet)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return "", errors.New("not a magnet link")
	}
	for _, xt := range u.Query()["xt"] {
		v, ok := strings.CutPrefix(strings.ToLower(xt), "urn:btih:")
		if !ok {
			continue
		}
		switch len(v) {
		case 40:
			if _, err := hex.DecodeString(v); err == nil {
				return v, nil
			}
		case 32:
			if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(v)); err == nil {
				return hex.EncodeToString(b), nil
			}
		}
	}
	return "", errors.New("magnet link has no btih info hash")
}

// fetchTorrent downloads a .torrent file, so that a stopped add can upload it: qBittorrent
// adds an uploaded file in the request itself, with its metadata, instead of fetching the
// link later in the background.
func (c *Client) fetchTorrent(ctx context.Context, link string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, fmt.Errorf("qbittorrent: fetch .torrent: %w", err)
	}
	// The link is a source's, not qBittorrent's: no session cookie goes with it.
	hc := &http.Client{Timeout: c.http.Timeout, Transport: c.http.Transport}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("qbittorrent: fetch .torrent: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qbittorrent: fetch .torrent %s: HTTP %d", link, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrentFile+1))
	if err != nil {
		return nil, fmt.Errorf("qbittorrent: fetch .torrent: %w", err)
	}
	if len(body) > maxTorrentFile {
		return nil, fmt.Errorf("qbittorrent: fetch .torrent %s: larger than %d bytes", link, maxTorrentFile)
	}
	return body, nil
}
