// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// A Paused add must come out stopped on qBittorrent 4.x (add field paused) and 5.x (field
// stopped) alike, and must never be able to start (docs/DESIGN.md §4.2.12). So Add:
//
//  1. uploads the .torrent file itself (fetching a URL first) instead of handing qBittorrent
//     a link to fetch in the background, and checks that the file is the release asked for;
//  2. sends both fields;
//  3. stops the torrent explicitly as soon as it is listed: torrents/stop on 5.x,
//     torrents/pause on 4.x;
//  4. returns only once qBittorrent lists it in a stopped state, and an error wrapping
//     client.ErrNotStopped when that does not happen within stopWait.
//
// Right after an add, qBittorrent can report checkingResumeData for a torrent that was
// added stopped, and queuedDL or downloading for one whose flag was ignored. Neither counts
// as stopped until a stopped state shows.

// prepareStopped returns the file to upload for a Paused add (req.TorrentFile, or the one
// at req.URL) and the info hash to verify. A magnet add has no file.
func (c *Client) prepareStopped(ctx context.Context, req client.AddRequest) ([]byte, string, error) {
	file := req.TorrentFile
	if len(file) == 0 && req.URL != "" {
		f, err := c.fetchTorrent(ctx, req.URL)
		if err != nil {
			return nil, "", err
		}
		file = f
	}
	want := strings.ToLower(strings.TrimSpace(req.InfoHash))
	var got string
	if len(file) > 0 {
		h, err := InfoHash(file)
		if err != nil {
			return nil, "", fmt.Errorf("qbittorrent: add stopped: not a .torrent file: %w", err)
		}
		got = h
	} else {
		h, err := magnetHash(req.Magnet)
		if err != nil {
			return nil, "", fmt.Errorf("qbittorrent: add stopped: %w", err)
		}
		got = h
	}
	if want != "" && got != want {
		return nil, "", fmt.Errorf("qbittorrent: add stopped: the torrent's info hash is %s, not %s; not added", got, want)
	}
	return file, got, nil
}

// ensureStopped waits until qBittorrent lists hash, and stops it on every check until it is
// listed stopped after a stop, or stopWait is over.
func (c *Client) ensureStopped(ctx context.Context, hash string) error {
	state, stops := "not listed", 0
	for deadline := time.Now().Add(c.stopWait); ; {
		t, err := c.info(ctx, hash)
		if err != nil {
			return err
		}
		if t != nil {
			state = t.State
			// The first stop goes out whatever the state: stopping a stopped torrent changes
			// nothing.
			if stops > 0 && stopped(state) {
				return nil
			}
			if err := c.stop(ctx, hash); err != nil {
				return err
			}
			stops++
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("qbittorrent: %w: %s is %s %s after the add (%d stop requests)",
				client.ErrNotStopped, hash, state, c.stopWait, stops)
		}
		if err := sleep(ctx, c.stopPoll); err != nil {
			return err
		}
	}
}

// info returns qBittorrent's entry for hash, nil when it is not listed.
func (c *Client) info(ctx context.Context, hash string) (*torrentInfo, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/torrents/info?"+url.Values{"hashes": {hash}}.Encode(), nil, "")
	if err != nil {
		return nil, err
	}
	var infos []torrentInfo
	if err := json.Unmarshal(body, &infos); err != nil {
		return nil, fmt.Errorf("qbittorrent: decode torrents: %w", err)
	}
	for i := range infos {
		if strings.EqualFold(infos[i].Hash, hash) {
			return &infos[i], nil
		}
	}
	return nil, nil
}

// stop stops a torrent: torrents/stop from WebUI API 2.11 (qBittorrent 5) on,
// torrents/pause before. When the endpoint is missing (404) the other one is tried.
func (c *Client) stop(ctx context.Context, hash string) error {
	return c.startStop(ctx, hash, "/api/v2/torrents/stop", "/api/v2/torrents/pause")
}

// startStop posts hash to the endpoint v5 (qBittorrent 5) or its older name v4.
func (c *Client) startStop(ctx context.Context, hash, v5, v4 string) error {
	paths := []string{v5, v4}
	if !c.hasStopAPI(ctx) {
		paths[0], paths[1] = paths[1], paths[0]
	}
	form := []byte(url.Values{"hashes": {hash}}.Encode())
	var err error
	for _, p := range paths {
		_, err = c.do(ctx, http.MethodPost, p, form, "application/x-www-form-urlencoded")
		var ae *APIError
		if err == nil || !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
			return err
		}
	}
	return err
}

// hasStopAPI reports whether the WebUI API is 2.11 or later (qBittorrent 5), where pause
// became stop. An unknown version counts as yes; stop falls back to pause on a 404.
func (c *Client) hasStopAPI(ctx context.Context) bool {
	c.mu.Lock()
	v := c.webAPI
	c.mu.Unlock()
	if v == "" {
		got, err := c.Version(ctx)
		if err != nil || got == "" {
			return true
		}
		v = got
		c.mu.Lock()
		c.webAPI = v
		c.mu.Unlock()
	}
	var major, minor int
	if _, err := fmt.Sscanf(v, "%d.%d", &major, &minor); err != nil {
		return true
	}
	return major > 2 || (major == 2 && minor >= 11)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
