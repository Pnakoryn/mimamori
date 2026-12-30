// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

// FileList implements client.FileSelector (torrents/files). An answer without file indexes
// (before WebUI API 2.8.2) is an error: the position is not a safe substitute.
func (c *Client) FileList(ctx context.Context, hash string) ([]client.File, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/torrents/files?"+url.Values{"hash": {hash}}.Encode(), nil, "")
	if err != nil {
		return nil, err
	}
	var files []struct {
		Index    *int    `json:"index"`
		Name     string  `json:"name"`
		Priority int     `json:"priority"`
		Progress float64 `json:"progress"`
	}
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("qbittorrent: decode files: %w", err)
	}
	out := make([]client.File, 0, len(files))
	for _, f := range files {
		if f.Index == nil {
			return nil, errors.New("qbittorrent: the file list has no file indexes (qBittorrent is too old)")
		}
		out = append(out, client.File{Index: *f.Index, Path: f.Name, Selected: f.Priority > 0, Progress: f.Progress})
	}
	return out, nil
}

// SelectFiles implements client.FileSelector (torrents/filePrio). The file list shows a new
// priority at once, but qBittorrent goes on reporting a finished torrent as complete for a
// moment after another file was selected, so it waits for both, at most stopWait.
func (c *Client) SelectFiles(ctx context.Context, hash string, on, off []int) error {
	want := map[int]bool{}
	for _, set := range []struct {
		ids  []int
		prio string
	}{{off, "0"}, {on, "1"}} {
		if len(set.ids) == 0 {
			continue
		}
		ids := make([]string, len(set.ids))
		for i, id := range set.ids {
			ids[i], want[id] = strconv.Itoa(id), set.prio == "1"
		}
		form := url.Values{"hash": {hash}, "id": {strings.Join(ids, "|")}, "priority": {set.prio}}
		if _, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/filePrio", []byte(form.Encode()), "application/x-www-form-urlencoded"); err != nil {
			return err
		}
	}
	for deadline := time.Now().Add(c.stopWait); ; {
		files, err := c.FileList(ctx, hash)
		if err != nil {
			return err
		}
		seen, missing := 0, false // missing: a file selected now is not complete
		for _, f := range files {
			if sel, ok := want[f.Index]; ok && sel == f.Selected {
				seen++
				missing = missing || sel && f.Progress < 1
			}
		}
		if seen == len(want) {
			if !missing {
				return nil
			}
			t, err := c.info(ctx, hash)
			if err != nil {
				return err
			}
			if t != nil && t.Progress < 1 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("qbittorrent: the file selection of %s did not take effect within %s", hash, c.stopWait)
		}
		if err := sleep(ctx, c.stopPoll); err != nil {
			return err
		}
	}
}

// Start implements client.FileSelector: torrents/start on qBittorrent 5, torrents/resume before.
func (c *Client) Start(ctx context.Context, hash string) error {
	return c.startStop(ctx, hash, "/api/v2/torrents/start", "/api/v2/torrents/resume")
}

// Retag implements client.FileSelector (torrents/addTags and removeTags).
func (c *Client) Retag(ctx context.Context, hash string, add, remove []string) error {
	for _, r := range []struct {
		path string
		tags []string
	}{{"/api/v2/torrents/addTags", add}, {"/api/v2/torrents/removeTags", remove}} {
		if len(r.tags) == 0 {
			continue
		}
		form := url.Values{"hashes": {hash}, "tags": {strings.Join(r.tags, ",")}}
		if _, err := c.do(ctx, http.MethodPost, r.path, []byte(form.Encode()), "application/x-www-form-urlencoded"); err != nil {
			return err
		}
	}
	return nil
}
