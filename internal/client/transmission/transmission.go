// SPDX-License-Identifier: GPL-3.0-or-later

// Package transmission implements client.DownloadClient on top of the Transmission RPC
// (JSON over HTTP, Transmission 3.00 and later; rpc-version 16).
package transmission

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

const maxBody = 8 << 20

// categoryPrefix marks the label that stands for the category: Transmission has labels only,
// so the category "anime" is the label "category:anime" and a tag is a plain label.
const categoryPrefix = "category:"

// ErrNotConfigured means no Transmission URL is set.
var ErrNotConfigured = client.NotConfigured("transmission: no URL configured; set url in the [client] section")

// ErrLogin means Transmission rejected the configured credentials. It matches
// provider.ErrUnauthorized.
var ErrLogin = provider.Unauthorized("transmission: login failed (wrong username or password?)")

// APIError reports an unexpected HTTP status or an RPC result other than "success".
type APIError struct {
	Method string
	Status int
	Result string
}

func (e *APIError) Error() string {
	if e.Result != "" {
		return fmt.Sprintf("transmission: %s: %s", e.Method, e.Result)
	}
	return fmt.Sprintf("transmission: %s: HTTP %d", e.Method, e.Status)
}

// Options configure a Client.
type Options struct {
	URL      string // the daemon, e.g. http://host:9091 (the RPC path is added unless given)
	Username string
	// Password is read for every call, so a password changed in the web UI applies at once.
	Password func(ctx context.Context) (string, error)
	Category string // the default category
	PathMap  client.PathMap
	HTTP     *http.Client // nil: a default one with a timeout
}

// Client talks to one Transmission daemon. It is safe for concurrent use.
type Client struct {
	endpoint string
	username string
	password func(ctx context.Context) (string, error)
	category string
	paths    client.PathMap
	http     *http.Client

	// stopWait is how long a Paused add may take to be listed stopped; stopPoll the interval.
	stopWait, stopPoll time.Duration

	mu      sync.Mutex // guards session
	session string     // X-Transmission-Session-Id, shared by all requests
}

var _ client.DownloadClient = (*Client)(nil)

// New builds a Client.
func New(o Options) (*Client, error) {
	u := strings.TrimRight(strings.TrimSpace(o.URL), "/")
	if u == "" {
		return nil, ErrNotConfigured
	}
	if !strings.HasSuffix(u, "/rpc") {
		u += "/transmission/rpc"
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	if o.HTTP != nil {
		cp := *o.HTTP
		hc = &cp
	}
	return &Client{endpoint: u, username: o.Username, password: o.Password, category: o.Category,
		paths: o.PathMap, http: hc, stopWait: 15 * time.Second, stopPoll: 200 * time.Millisecond}, nil
}

// RemotePath is a local path as Transmission sees it (path_map applied).
func (c *Client) RemotePath(local string) string { return c.paths.ToRemote(local) }

type rpcRequest struct {
	Method    string `json:"method"`
	Arguments any    `json:"arguments,omitempty"`
}

type rpcResponse struct {
	Result    string          `json:"result"`
	Arguments json.RawMessage `json:"arguments"`
}

// call performs one RPC. A 409 carries the session id to use: it is stored (all requests
// share it, so concurrent first requests do one handshake between them, not one each) and the
// request repeated. The daemon may change the id later, so a few repeats are allowed.
func (c *Client) call(ctx context.Context, method string, args any) (json.RawMessage, error) {
	body, err := json.Marshal(rpcRequest{Method: method, Arguments: args})
	if err != nil {
		return nil, err
	}
	var pass string
	if c.password != nil {
		if pass, err = c.password(ctx); err != nil {
			return nil, err
		}
	}
	for range 4 {
		c.mu.Lock()
		sid := c.session
		c.mu.Unlock()
		data, status, newSID, err := c.send(ctx, method, body, sid, pass)
		if err != nil {
			return nil, err
		}
		switch {
		case status == http.StatusConflict && newSID != "":
			c.mu.Lock()
			c.session = newSID
			c.mu.Unlock()
			continue
		case status == http.StatusUnauthorized:
			return nil, ErrLogin
		case status != http.StatusOK:
			return nil, &APIError{Method: method, Status: status}
		}
		var resp rpcResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, fmt.Errorf("transmission: %s: decode response: %w", method, err)
		}
		if resp.Result != "success" {
			return nil, &APIError{Method: method, Result: resp.Result}
		}
		return resp.Arguments, nil
	}
	return nil, fmt.Errorf("transmission: %s: the session id kept changing", method)
}

func (c *Client) send(ctx context.Context, method string, body []byte, sid, pass string) (data []byte, status int, newSID string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if sid != "" {
		req.Header.Set("X-Transmission-Session-Id", sid)
	}
	if c.username != "" || pass != "" {
		req.SetBasicAuth(c.username, pass)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, "", fmt.Errorf("transmission: %s: %w", method, redactErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, "", fmt.Errorf("transmission: %s: read body: %w", method, err)
	}
	return data, resp.StatusCode, resp.Header.Get("X-Transmission-Session-Id"), nil
}

// redactErr keeps a URL error's cause but drops the URL, which may hold credentials.
func redactErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

// Version returns the daemon version ("4.0.5 (...)") and its RPC version (session-get).
func (c *Client) Version(ctx context.Context) (version string, rpc int, err error) {
	raw, err := c.call(ctx, "session-get", map[string]any{"fields": []string{"version", "rpc-version"}})
	if err != nil {
		return "", 0, err
	}
	var s struct {
		Version string `json:"version"`
		RPC     int    `json:"rpc-version"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", 0, fmt.Errorf("transmission: decode session: %w", err)
	}
	return s.Version, s.RPC, nil
}

type addedTorrent struct {
	Hash string `json:"hashString"`
}

// Add implements client.DownloadClient. A Paused add is sent stopped and then checked: the
// torrent must be the release asked for and be listed stopped, else it is stopped again
// until stopWait is over (an error wrapping client.ErrNotStopped).
func (c *Client) Add(ctx context.Context, req client.AddRequest) error {
	args := map[string]any{}
	switch link := firstNonEmpty(req.Magnet, req.URL); {
	case len(req.TorrentFile) > 0:
		args["metainfo"] = base64.StdEncoding.EncodeToString(req.TorrentFile)
	case link != "":
		args["filename"] = link
	default:
		return errors.New("transmission: add: neither URL, magnet nor torrent file set")
	}
	if req.SavePath != "" {
		args["download-dir"] = c.paths.ToRemote(req.SavePath)
	}
	var labels []string
	if category := firstNonEmpty(req.Category, c.category); category != "" {
		labels = append(labels, categoryPrefix+category)
	}
	labels = append(labels, req.Tags...)
	if len(labels) > 0 {
		args["labels"] = labels
	}
	if req.Paused {
		args["paused"] = true
	}
	raw, err := c.call(ctx, "torrent-add", args)
	if err != nil {
		return err
	}
	var added struct {
		Added     *addedTorrent `json:"torrent-added"`
		Duplicate *addedTorrent `json:"torrent-duplicate"`
	}
	if err := json.Unmarshal(raw, &added); err != nil {
		return fmt.Errorf("transmission: decode add result: %w", err)
	}
	if added.Added == nil && added.Duplicate != nil {
		// The torrent was there before this add: it is not ours to label, stop or remove.
		return fmt.Errorf("transmission: add: torrent %s is already in the client", strings.ToLower(added.Duplicate.Hash))
	}
	t := added.Added
	if t == nil {
		return errors.New("transmission: add: torrent rejected (invalid link)")
	}
	if !req.Paused {
		return nil
	}
	hash := strings.ToLower(t.Hash)
	if want := strings.ToLower(strings.TrimSpace(req.InfoHash)); want != "" && want != hash {
		_ = c.Remove(ctx, hash, true)
		return fmt.Errorf("transmission: add stopped: the torrent's info hash is %s, not %s; removed", hash, want)
	}
	return c.ensureStopped(ctx, hash)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ensureStopped checks that hash is listed stopped, stopping it again on every check that
// finds it running, until stopWait is over.
func (c *Client) ensureStopped(ctx context.Context, hash string) error {
	state := "not listed"
	for deadline := time.Now().Add(c.stopWait); ; {
		ts, err := c.get(ctx, []string{hash})
		if err != nil {
			return err
		}
		if len(ts) > 0 {
			if ts[0].Status == statusStopped {
				return nil
			}
			state = ts[0].clientState()
			if _, err := c.call(ctx, "torrent-stop", map[string]any{"ids": []string{hash}}); err != nil {
				return err
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("transmission: %w: %s is %s %s after the add", client.ErrNotStopped, hash, state, c.stopWait)
		}
		if err := sleep(ctx, c.stopPoll); err != nil {
			return err
		}
	}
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

// Transmission's torrent statuses.
const (
	statusStopped      = 0
	statusCheckWait    = 1
	statusChecking     = 2
	statusDownloadWait = 3
	statusDownloading  = 4
	statusSeedWait     = 5
	statusSeeding      = 6
)

var statusNames = map[int]string{statusStopped: "stopped", statusCheckWait: "check wait", statusChecking: "checking",
	statusDownloadWait: "download wait", statusDownloading: "downloading", statusSeedWait: "seed wait", statusSeeding: "seeding"}

type torrentInfo struct {
	Hash       string   `json:"hashString"`
	Name       string   `json:"name"`
	Status     int      `json:"status"`
	Percent    float64  `json:"percentDone"`
	Dir        string   `json:"downloadDir"`
	Seeds      int      `json:"peersSendingToUs"`
	ETA        int64    `json:"eta"` // -1 unknown, -2 not available
	Labels     []string `json:"labels"`
	Error      int      `json:"error"`
	Stalled    bool     `json:"isStalled"`
	Downloaded int64    `json:"downloadedEver"`
}

var torrentFields = []string{"hashString", "name", "status", "percentDone", "downloadDir",
	"peersSendingToUs", "eta", "labels", "error", "isStalled", "downloadedEver"}

// get lists the torrents with the hashes (all when nil).
func (c *Client) get(ctx context.Context, hashes []string) ([]torrentInfo, error) {
	args := map[string]any{"fields": torrentFields}
	if hashes != nil {
		args["ids"] = hashes
	}
	raw, err := c.call(ctx, "torrent-get", args)
	if err != nil {
		return nil, err
	}
	var out struct {
		Torrents []torrentInfo `json:"torrents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("transmission: decode torrents: %w", err)
	}
	return out.Torrents, nil
}

func (i torrentInfo) clientState() string {
	if n, ok := statusNames[i.Status]; ok {
		return n
	}
	return "status " + strconv.Itoa(i.Status)
}

// state folds Transmission's status into ours. A local error (3) fails the torrent; tracker
// warnings and errors (1, 2) do not. Progress decides "completed" so that seeding and stopped
// complete torrents count as done.
func (i torrentInfo) state() client.State {
	switch {
	case i.Error == 3:
		return client.StateFailed
	case i.Percent >= 1:
		return client.StateCompleted
	}
	switch i.Status {
	case statusDownloading:
		if i.Stalled {
			return client.StateStalled
		}
		return client.StateDownloading
	case statusSeedWait, statusSeeding:
		return client.StateCompleted
	}
	return client.StateQueued
}

// List implements client.DownloadClient. Tags are the labels other than the category's.
func (c *Client) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	infos, err := c.get(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]client.Torrent, 0, len(infos))
	for _, i := range infos {
		if tag != "" && !slices.Contains(i.Labels, tag) {
			continue
		}
		t := client.Torrent{
			Hash:        strings.ToLower(i.Hash),
			Name:        i.Name,
			State:       i.state(),
			Progress:    min(max(i.Percent, 0), 1),
			SavePath:    c.paths.ToLocal(i.Dir),
			Seeds:       max(i.Seeds, 0),
			Stopped:     i.Status == statusStopped,
			Downloaded:  max(i.Downloaded, 0),
			ClientState: i.clientState(),
		}
		if i.ETA > 0 {
			t.ETA = time.Duration(i.ETA) * time.Second
		}
		if t.SavePath != "" && i.Name != "" {
			t.ContentPath = filepath.Join(t.SavePath, i.Name) // Transmission has no content path of its own
		}
		for _, l := range i.Labels {
			if cat, ok := strings.CutPrefix(l, categoryPrefix); ok {
				t.Category = cat
			} else if l != "" {
				t.Tags = append(t.Tags, l)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// Remove implements client.DownloadClient. Transmission answers "success" for a hash it
// does not have.
func (c *Client) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	_, err := c.call(ctx, "torrent-remove", map[string]any{"ids": []string{hash}, "delete-local-data": deleteFiles})
	return err
}
