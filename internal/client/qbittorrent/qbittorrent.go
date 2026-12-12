// SPDX-License-Identifier: GPL-3.0-or-later

// Package qbittorrent implements client.DownloadClient on top of the
// qBittorrent WebUI API v2.
package qbittorrent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

const maxBody = 8 << 20

// ErrNotConfigured means no qBittorrent URL is set.
var ErrNotConfigured = client.NotConfigured("qbittorrent: no URL configured; enter the address of the web interface in the qBittorrent form under Settings, Download client")

// ErrLogin means qBittorrent rejected the configured credentials. It matches
// provider.ErrUnauthorized.
var ErrLogin = provider.Unauthorized("qbittorrent: login failed (wrong username or password?)")

// APIError reports an unexpected HTTP status.
type APIError struct {
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("qbittorrent: %s: HTTP %d: %s", e.Path, e.Status, e.Body)
}

// Client talks to one qBittorrent instance. It is safe for concurrent use.
type Client struct {
	base     string
	username string
	password config.Secret // a Secret, so that a formatted Client does not show it
	category string
	paths    client.PathMap
	http     *http.Client

	// stopWait is how long a Paused add may take to be listed stopped; stopPoll is the
	// interval between checks.
	stopWait, stopPoll time.Duration

	mu         sync.Mutex // guards login, session, categories and webAPI
	session    uint64     // incremented by every successful login
	categories map[string]bool
	webAPI     string // the WebUI API version, once known
}

var (
	_ client.DownloadClient = (*Client)(nil)
	_ client.FileMover      = (*Client)(nil)
)

// New builds a Client from the qbittorrent config section. A nil httpClient
// uses a default one with a timeout; the cookie jar is always replaced.
func New(cfg config.QBittorrent, httpClient *http.Client) (*Client, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, ErrNotConfigured
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	if httpClient != nil {
		cp := *httpClient
		hc = &cp
	}
	hc.Jar = jar
	return &Client{
		base:       strings.TrimRight(cfg.URL, "/"),
		username:   cfg.Username,
		password:   cfg.Password,
		category:   cfg.Category,
		paths:      client.NewPathMap(cfg.PathMap),
		http:       hc,
		stopWait:   15 * time.Second,
		stopPoll:   200 * time.Millisecond,
		categories: map[string]bool{},
	}, nil
}

// SupportsIncompleteDir implements client.IncompleteDirClient.
func (c *Client) SupportsIncompleteDir() bool { return true }

// Version returns the WebUI API version (app/webapiVersion).
func (c *Client) Version(ctx context.Context) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/app/webapiVersion", nil, "")
	return strings.TrimSpace(string(body)), err
}

// AppVersion returns the qBittorrent version (app/version), e.g. "v5.0.2".
func (c *Client) AppVersion(ctx context.Context) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/app/version", nil, "")
	return strings.TrimSpace(string(body)), err
}

// DefaultSavePath returns qBittorrent's default save path as qBittorrent sees it
// (app/defaultSavePath), without path mapping.
func (c *Client) DefaultSavePath(ctx context.Context) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/app/defaultSavePath", nil, "")
	return strings.TrimSpace(string(body)), err
}

// CategorySavePath reports whether the category exists and its save path as
// qBittorrent sees it (empty when the category has none).
func (c *Client) CategorySavePath(ctx context.Context, name string) (savePath string, exists bool, err error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/torrents/categories", nil, "")
	if err != nil {
		return "", false, err
	}
	var cats map[string]struct {
		SavePath string `json:"savePath"`
	}
	if err := json.Unmarshal(body, &cats); err != nil {
		return "", false, fmt.Errorf("qbittorrent: decode categories: %w", err)
	}
	cat, ok := cats[name]
	return cat.SavePath, ok, nil
}

// RemotePath is a local path as qBittorrent sees it (path_map applied).
func (c *Client) RemotePath(local string) string { return c.paths.ToRemote(local) }

// Add implements client.DownloadClient. A Paused add goes the way stopped.go describes.
func (c *Client) Add(ctx context.Context, req client.AddRequest) error {
	link := req.Magnet
	if link == "" {
		link = req.URL
	}
	file := req.TorrentFile
	if link == "" && len(file) == 0 {
		return errors.New("qbittorrent: add: neither URL, magnet nor torrent file set")
	}
	// qBittorrent splits urls on newlines and adds every entry.
	if strings.ContainsFunc(link, unicode.IsControl) {
		return errors.New("qbittorrent: add: the link contains a control character")
	}
	var hash string
	if req.Paused {
		var err error
		if file, hash, err = c.prepareStopped(ctx, req); err != nil {
			return err
		}
	}
	category := req.Category
	if category == "" {
		category = c.category
	}
	if category != "" {
		if err := c.ensureCategory(ctx, category); err != nil {
			return err
		}
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	field := func(k, v string) { _ = mw.WriteField(k, v) }
	if len(file) > 0 {
		name := hash
		if name == "" {
			name = "upload"
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename="%s.torrent"`, name))
		h.Set("Content-Type", "application/x-bittorrent")
		part, err := mw.CreatePart(h)
		if err != nil {
			return err
		}
		if _, err := part.Write(file); err != nil {
			return err
		}
	} else {
		field("urls", link)
	}
	if req.SavePath != "" {
		field("savepath", c.paths.ToRemote(req.SavePath))
	}
	if req.DownloadDir != "" {
		// Incomplete files go to downloadPath; qBittorrent moves them to savepath when done.
		field("useDownloadPath", "true")
		field("downloadPath", c.paths.ToRemote(req.DownloadDir))
	}
	if category != "" {
		field("category", category)
	}
	if len(req.Tags) > 0 {
		field("tags", strings.Join(req.Tags, ","))
	}
	if req.Paused {
		field("paused", "true")  // qBittorrent 4.x
		field("stopped", "true") // qBittorrent 5.x
	}
	if err := mw.Close(); err != nil {
		return err
	}
	body, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/add", buf.Bytes(), mw.FormDataContentType())
	if err != nil {
		return err
	}
	if strings.HasPrefix(strings.TrimSpace(string(body)), "Fails") {
		return errors.New("qbittorrent: add: torrent rejected (invalid link or already present)")
	}
	if req.Paused {
		return c.ensureStopped(ctx, hash)
	}
	return nil
}

// ensureCategory creates the category once per process if qBittorrent does
// not know it yet.
func (c *Client) ensureCategory(ctx context.Context, name string) error {
	c.mu.Lock()
	known := c.categories[name]
	c.mu.Unlock()
	if known {
		return nil
	}
	body, err := c.do(ctx, http.MethodGet, "/api/v2/torrents/categories", nil, "")
	if err != nil {
		return err
	}
	var cats map[string]json.RawMessage
	if err := json.Unmarshal(body, &cats); err != nil {
		return fmt.Errorf("qbittorrent: decode categories: %w", err)
	}
	if _, ok := cats[name]; !ok {
		form := url.Values{"category": {name}}
		_, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/createCategory", []byte(form.Encode()), "application/x-www-form-urlencoded")
		var ae *APIError
		// 409 means it exists already (created concurrently).
		if err != nil && (!errors.As(err, &ae) || ae.Status != http.StatusConflict) {
			return err
		}
	}
	c.mu.Lock()
	c.categories[name] = true
	c.mu.Unlock()
	return nil
}

type torrentInfo struct {
	Hash     string  `json:"hash"`
	Name     string  `json:"name"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	SavePath string  `json:"save_path"`
	// ContentPath is the absolute path of the torrent's content (file or root folder).
	ContentPath string `json:"content_path"`
	Seeds       int    `json:"num_seeds"`
	ETA         int64  `json:"eta"`
	Tags        string `json:"tags"`
	Category    string `json:"category"`
	// Downloaded is the payload downloaded so far, in bytes.
	Downloaded int64 `json:"downloaded"`
}

// qBittorrent reports 8640000 s (100 days) as "infinity".
const etaInfinity = 8640000

// List implements client.DownloadClient.
func (c *Client) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	path := "/api/v2/torrents/info"
	if tag != "" {
		path += "?" + url.Values{"tag": {tag}}.Encode()
	}
	body, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	var infos []torrentInfo
	if err := json.Unmarshal(body, &infos); err != nil {
		return nil, fmt.Errorf("qbittorrent: decode torrents: %w", err)
	}
	out := make([]client.Torrent, 0, len(infos))
	for _, i := range infos {
		t := client.Torrent{
			Hash:        i.Hash,
			Name:        i.Name,
			State:       mapState(i.State, i.Progress),
			Progress:    i.Progress,
			SavePath:    c.paths.ToLocal(i.SavePath),
			Seeds:       i.Seeds,
			Category:    i.Category,
			Stopped:     stopped(i.State),
			Downloaded:  i.Downloaded,
			ClientState: i.State,
		}
		if i.ContentPath != "" {
			t.ContentPath = c.paths.ToLocal(i.ContentPath)
		}
		if i.ETA > 0 && i.ETA < etaInfinity {
			t.ETA = time.Duration(i.ETA) * time.Second
		}
		for _, s := range strings.Split(i.Tags, ",") {
			if s = strings.TrimSpace(s); s != "" {
				t.Tags = append(t.Tags, s)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// Remove implements client.DownloadClient.
func (c *Client) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	form := url.Values{"hashes": {hash}, "deleteFiles": {fmt.Sprint(deleteFiles)}}
	_, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/delete", []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}

// SetLocation implements client.FileMover (torrents/setLocation, dir through path_map).
func (c *Client) SetLocation(ctx context.Context, hash, dir string) error {
	form := url.Values{"hashes": {hash}, "location": {c.paths.ToRemote(dir)}}
	_, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/setLocation", []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}

// RenameFile implements client.FileMover (torrents/renameFile).
func (c *Client) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	form := url.Values{"hash": {hash}, "oldPath": {oldPath}, "newPath": {newPath}}
	_, err := c.do(ctx, http.MethodPost, "/api/v2/torrents/renameFile", []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}

// Files implements client.FileMover (torrents/files): the torrent's file names relative to
// its save path.
func (c *Client) Files(ctx context.Context, hash string) ([]string, error) {
	body, err := c.do(ctx, http.MethodGet, "/api/v2/torrents/files?"+url.Values{"hash": {hash}}.Encode(), nil, "")
	if err != nil {
		return nil, err
	}
	var files []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &files); err != nil {
		return nil, fmt.Errorf("qbittorrent: decode files: %w", err)
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out, nil
}

// stopped reports the states of a paused (4.x) or stopped (5.x) torrent. Every other state
// counts as not stopped, the transient ones (checkingResumeData, moving, ...) too, and so do
// queuedDL and queuedUP: a queued torrent starts by itself.
func stopped(s string) bool {
	switch s {
	case "pausedDL", "stoppedDL", "pausedUP", "stoppedUP":
		return true
	}
	return false
}

// mapState folds qBittorrent's many states into ours. Progress decides
// "completed" so that seeding, paused and checking states all count as done.
func mapState(s string, progress float64) client.State {
	switch s {
	case "error", "missingFiles":
		return client.StateFailed
	case "stalledDL":
		return client.StateStalled
	case "moving":
		// The files are still being moved: not completed until the move has finished.
		return client.StateDownloading
	}
	if progress >= 1 {
		return client.StateCompleted
	}
	switch s {
	case "downloading", "forcedDL", "metaDL", "forcedMetaDL", "moving":
		return client.StateDownloading
	case "queuedDL", "checkingDL", "checkingResumeData", "allocating", "pausedDL", "stoppedDL":
		return client.StateQueued
	case "uploading", "stalledUP", "forcedUP", "queuedUP", "checkingUP", "pausedUP", "stoppedUP":
		return client.StateCompleted
	}
	return client.StateDownloading
}

func (c *Client) login(ctx context.Context) error {
	form := url.Values{"username": {c.username}, "password": {c.password.Reveal()}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", c.base)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("qbittorrent: login: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	// qBittorrent 5.2+ answers a login with 204 and no body on success and 401 on bad
	// credentials; older versions with 200 and "Ok." or "Fails.".
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return errors.New("qbittorrent: login: banned after too many failed attempts (HTTP 403)")
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrLogin
	case resp.StatusCode == http.StatusNoContent:
		return nil
	case resp.StatusCode != http.StatusOK:
		return &APIError{Path: "/api/v2/auth/login", Status: resp.StatusCode, Body: snippet(body)}
	case strings.HasPrefix(strings.TrimSpace(string(body)), "Fails"):
		return ErrLogin
	}
	return nil
}

// do performs a request, logging in first when there is no session and again
// when qBittorrent answers 403 (expired SID).
func (c *Client) do(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, error) {
	seen := c.sessionGen()
	if !c.hasSession() {
		if err := c.relogin(ctx, seen); err != nil {
			return nil, err
		}
		seen = c.sessionGen()
	}
	data, status, err := c.send(ctx, method, path, body, contentType)
	if err != nil {
		return nil, err
	}
	if status == http.StatusForbidden {
		if err := c.relogin(ctx, seen); err != nil {
			return nil, err
		}
		if data, status, err = c.send(ctx, method, path, body, contentType); err != nil {
			return nil, err
		}
	}
	if status < 200 || status > 299 {
		return nil, &APIError{Path: path, Status: status, Body: snippet(data)}
	}
	return data, nil
}

func (c *Client) hasSession() bool {
	u, err := url.Parse(c.base)
	if err != nil {
		return false
	}
	return len(c.http.Jar.Cookies(u)) > 0
}

func (c *Client) sessionGen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// relogin logs in unless another request already did since the caller saw session
// generation seen: concurrent requests that find no or an expired session share one
// login instead of each starting a new session (which a server keeping only the newest
// SID would answer with 403 for the others).
func (c *Client) relogin(ctx context.Context, seen uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != seen && c.hasSession() {
		return nil
	}
	if err := c.login(ctx); err != nil {
		return err
	}
	c.session++
	return nil
}

func (c *Client) send(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, int, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return nil, 0, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Referer", c.base)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("qbittorrent: %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, fmt.Errorf("qbittorrent: %s: read body: %w", path, err)
	}
	return data, resp.StatusCode, nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
