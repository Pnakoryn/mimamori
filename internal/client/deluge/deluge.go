// SPDX-License-Identifier: GPL-3.0-or-later

// Package deluge implements client.DownloadClient on top of the Deluge Web UI JSON-RPC
// (`POST /json`), which forwards core.* calls to the Deluge daemon.
package deluge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

const maxBody = 32 << 20

// ErrNotConfigured means no Deluge Web UI URL is set.
var ErrNotConfigured = client.NotConfigured("deluge: no URL configured; set url on the [client] table")

// ErrLogin means the Web UI rejected the configured password. It matches
// provider.ErrUnauthorized.
var ErrLogin = provider.Unauthorized("deluge: login failed (wrong Web UI password?)")

// ErrNoLabelPlugin means the Label plugin is not enabled in Deluge. Tags are stored as
// labels, so without it the dispatcher could not find its torrents again.
var ErrNoLabelPlugin = errors.New("deluge: the Label plugin is not enabled (Deluge: Preferences, Plugins, Label)")

// APIError reports an unexpected HTTP status.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string { return fmt.Sprintf("deluge: /json: HTTP %d: %s", e.Status, e.Body) }

// RPCError is an error the Web UI or the daemon answered a call with.
type RPCError struct {
	Method  string
	Message string
	Code    int
}

func (e *RPCError) Error() string { return fmt.Sprintf("deluge: %s: %s", e.Method, e.Message) }

// notAuthenticated reports the answer to a call without a (valid) session.
func (e *RPCError) notAuthenticated() bool {
	return e.Code == 1 || strings.EqualFold(e.Message, "Not authenticated")
}

// Options configure a Client.
type Options struct {
	URL string // the Web UI, e.g. http://10.0.0.50:8112
	// Daemon picks the daemon the Web UI connects to when it is not connected: a host ID, a
	// "host:port" or a host name. Empty: the first host the Web UI knows.
	Daemon string
	// Password reads the Web UI password; it is asked at every login, so a changed password
	// applies as soon as the session ends.
	Password func(ctx context.Context) (string, error)
	PathMap  []config.PathMapping
	HTTP     *http.Client // nil: a default one with a timeout; the cookie jar is always replaced
}

// Client talks to one Deluge Web UI. It is safe for concurrent use.
type Client struct {
	base     string
	daemon   string
	password func(ctx context.Context) (string, error)
	paths    client.PathMap
	http     *http.Client

	// stopWait is how long a Paused add may take to be listed stopped; stopPoll is the
	// interval between checks.
	stopWait, stopPoll time.Duration

	id atomic.Int64

	mu      sync.Mutex // guards login, session, labels and labelOK
	session uint64     // incremented by every successful login
	labels  map[string]bool
	labelOK bool // the Label plugin is known to be enabled
}

var _ client.DownloadClient = (*Client)(nil)

// New builds a Client. An empty URL is allowed: every call then fails with ErrNotConfigured.
func New(o Options) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	if o.HTTP != nil {
		cp := *o.HTTP
		hc = &cp
	}
	hc.Jar = jar
	pw := o.Password
	if pw == nil {
		pw = func(context.Context) (string, error) { return "", nil }
	}
	return &Client{
		base:     strings.TrimRight(strings.TrimSpace(o.URL), "/"),
		daemon:   strings.TrimSpace(o.Daemon),
		password: pw,
		paths:    client.NewPathMap(o.PathMap),
		http:     hc,
		stopWait: 15 * time.Second,
		stopPoll: 200 * time.Millisecond,
		labels:   map[string]bool{},
	}, nil
}

// RemotePath is a local path as Deluge sees it (path_map applied).
func (c *Client) RemotePath(local string) string { return c.paths.ToRemote(local) }

// statusKeys are the torrent fields List asks for. Deluge 2 names the save path
// "download_location" (and, since 2.0, also "save_path").
var statusKeys = []string{"name", "state", "progress", "download_location", "save_path", "num_seeds",
	"eta", "label", "total_done"}

type status struct {
	Name     string  `json:"name"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"` // 0..100
	Location string  `json:"download_location"`
	SavePath string  `json:"save_path"`
	Seeds    int     `json:"num_seeds"`
	ETA      float64 `json:"eta"`
	Label    string  `json:"label"`
	Done     int64   `json:"total_done"`
}

// Add implements client.DownloadClient. Torrents are uploaded as files (a link is fetched
// here first) or added as magnets, with the save path mapped and the label set; a Paused
// add goes the way the doc of ensureStopped describes.
func (c *Client) Add(ctx context.Context, req client.AddRequest) error {
	file := req.TorrentFile
	magnet := ""
	if len(file) == 0 {
		switch {
		case req.Magnet != "":
			magnet = req.Magnet
		case strings.HasPrefix(strings.ToLower(req.URL), "magnet:"):
			magnet = req.URL
		case req.URL != "":
			f, err := torrentfile.Fetch(ctx, c.http, req.URL)
			if err != nil {
				return fmt.Errorf("deluge: %w", err)
			}
			file = f
		default:
			return errors.New("deluge: add: neither URL, magnet nor torrent file set")
		}
	}
	var hash string
	if len(file) > 0 {
		h, err := torrentfile.InfoHash(file)
		if err != nil {
			return fmt.Errorf("deluge: add: not a .torrent file: %w", err)
		}
		hash = h
	} else {
		h, err := torrentfile.MagnetHash(magnet)
		if err != nil {
			return fmt.Errorf("deluge: add: %w", err)
		}
		hash = h
	}
	if want := strings.ToLower(strings.TrimSpace(req.InfoHash)); want != "" && want != hash {
		return fmt.Errorf("deluge: add: the torrent's info hash is %s, not %s; not added", hash, want)
	}
	label := labelFor(req)
	if label != "" {
		if err := c.ensureLabel(ctx, label); err != nil {
			return err
		}
	}

	opts := map[string]any{"add_paused": req.Paused}
	if req.SavePath != "" {
		opts["download_location"] = c.paths.ToRemote(req.SavePath)
	}
	var (
		res json.RawMessage
		err error
	)
	if len(file) > 0 {
		res, err = c.call(ctx, "core.add_torrent_file", hash+".torrent", base64.StdEncoding.EncodeToString(file), opts)
	} else {
		res, err = c.call(ctx, "core.add_torrent_magnet", magnet, opts)
	}
	if err != nil {
		return err
	}
	var added *string
	if err := json.Unmarshal(res, &added); err != nil || added == nil || *added == "" {
		return errors.New("deluge: add: torrent rejected (invalid or already present)")
	}
	if label != "" {
		if _, err := c.call(ctx, "label.set_torrent", *added, label); err != nil {
			// Without its label the torrent would run untracked and block a new add.
			if rerr := c.Remove(ctx, *added, false); rerr != nil {
				return errors.Join(err, fmt.Errorf("deluge: remove the unlabelled torrent: %w", rerr))
			}
			return err
		}
	}
	if req.Paused {
		return c.ensureStopped(ctx, *added)
	}
	return nil
}

// ensureStopped waits until Deluge lists hash, and returns once it lists it Paused. The
// torrent was added with add_paused; if it shows another state (the flag was ignored), it is
// paused explicitly, once, and an error wrapping client.ErrNotStopped follows when it does
// not come out paused within stopWait.
func (c *Client) ensureStopped(ctx context.Context, hash string) error {
	state, stops := "not listed", 0
	for deadline := time.Now().Add(c.stopWait); ; {
		st, err := c.status(ctx, hash)
		if err != nil {
			return err
		}
		if st != nil {
			state = st.State
			if isStopped(state) {
				return nil
			}
			if stops == 0 {
				if err := c.pause(ctx, hash); err != nil {
					return err
				}
				stops++
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("deluge: %w: %s is %s %s after the add (%d pause requests)",
				client.ErrNotStopped, hash, state, c.stopWait, stops)
		}
		if err := sleep(ctx, c.stopPoll); err != nil {
			return err
		}
	}
}

// pause pauses a torrent: core.pause_torrents on Deluge 2, core.pause_torrent before.
func (c *Client) pause(ctx context.Context, hash string) error {
	_, err := c.call(ctx, "core.pause_torrents", []string{hash})
	var re *RPCError
	if errors.As(err, &re) && !re.notAuthenticated() {
		_, err = c.call(ctx, "core.pause_torrent", []string{hash})
	}
	return err
}

// Recheck makes Deluge verify the torrent's files against its pieces again.
func (c *Client) Recheck(ctx context.Context, hash string) error {
	_, err := c.call(ctx, "core.force_recheck", []string{strings.ToLower(hash)})
	return err
}

// status returns Deluge's entry for hash, nil when it is not listed.
func (c *Client) status(ctx context.Context, hash string) (*status, error) {
	res, err := c.call(ctx, "core.get_torrent_status", hash, statusKeys)
	if err != nil {
		var re *RPCError
		if errors.As(err, &re) && strings.Contains(strings.ToLower(re.Message), "not in session") {
			return nil, nil
		}
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(res, &m); err != nil {
		return nil, fmt.Errorf("deluge: decode torrent: %w", err)
	}
	if len(m) == 0 {
		return nil, nil
	}
	var st status
	if err := json.Unmarshal(res, &st); err != nil {
		return nil, fmt.Errorf("deluge: decode torrent: %w", err)
	}
	return &st, nil
}

// List implements client.DownloadClient.
func (c *Client) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	if tag != "" {
		if err := c.requireLabelPlugin(ctx); err != nil {
			return nil, err
		}
	}
	res, err := c.call(ctx, "core.get_torrents_status", map[string]any{}, statusKeys)
	if err != nil {
		return nil, err
	}
	var all map[string]status
	if err := json.Unmarshal(res, &all); err != nil {
		return nil, fmt.Errorf("deluge: decode torrents: %w", err)
	}
	out := make([]client.Torrent, 0, len(all))
	for hash, st := range all {
		tags := tagsOf(st.Label)
		if tag != "" && !containsTag(tags, tag) {
			continue
		}
		loc := st.SavePath
		if loc == "" {
			loc = st.Location
		}
		t := client.Torrent{
			Hash:        strings.ToLower(hash),
			Name:        st.Name,
			State:       mapState(st.State, st.Progress),
			Progress:    min(max(st.Progress/100, 0), 1),
			SavePath:    c.paths.ToLocal(loc),
			Seeds:       max(st.Seeds, 0),
			Tags:        tags,
			Category:    st.Label,
			Stopped:     isStopped(st.State),
			Downloaded:  max(st.Done, 0),
			ClientState: st.State,
		}
		if st.ETA > 0 {
			t.ETA = time.Duration(st.ETA) * time.Second
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hash < out[j].Hash })
	return out, nil
}

// Remove implements client.DownloadClient. A torrent Deluge does not have is not an error.
func (c *Client) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	hash = strings.ToLower(hash)
	st, err := c.status(ctx, hash)
	if err != nil || st == nil {
		return err
	}
	_, err = c.call(ctx, "core.remove_torrent", hash, deleteFiles)
	var re *RPCError
	if errors.As(err, &re) && strings.Contains(strings.ToLower(re.Message), "not in session") {
		return nil
	}
	return err
}

// Version returns the daemon's version.
func (c *Client) Version(ctx context.Context) (string, error) {
	res, err := c.call(ctx, "daemon.info")
	var re *RPCError
	if errors.As(err, &re) && !re.notAuthenticated() {
		res, err = c.call(ctx, "daemon.get_version") // Deluge 1.x
	}
	if err != nil {
		return "", err
	}
	var v string
	_ = json.Unmarshal(res, &v)
	return v, nil
}

// Check logs in, connects to the daemon and verifies that the Label plugin is enabled.
func (c *Client) Check(ctx context.Context) error {
	if _, err := c.Version(ctx); err != nil {
		return err
	}
	return c.requireLabelPlugin(ctx)
}

// requireLabelPlugin fails with ErrNoLabelPlugin unless the plugin is enabled; it asks the
// daemon until the answer is yes.
func (c *Client) requireLabelPlugin(ctx context.Context) error {
	c.mu.Lock()
	ok := c.labelOK
	c.mu.Unlock()
	if ok {
		return nil
	}
	res, err := c.call(ctx, "core.get_enabled_plugins")
	if err != nil {
		return err
	}
	var plugins []string
	if err := json.Unmarshal(res, &plugins); err != nil {
		return fmt.Errorf("deluge: decode plugins: %w", err)
	}
	for _, p := range plugins {
		if strings.EqualFold(p, "label") {
			c.mu.Lock()
			c.labelOK = true
			c.mu.Unlock()
			return nil
		}
	}
	return ErrNoLabelPlugin
}

// ensureLabel creates the label once per process if the Label plugin does not know it yet.
func (c *Client) ensureLabel(ctx context.Context, label string) error {
	c.mu.Lock()
	known := c.labels[label]
	c.mu.Unlock()
	if known {
		return nil
	}
	if err := c.requireLabelPlugin(ctx); err != nil {
		return err
	}
	res, err := c.call(ctx, "label.get_labels")
	if err != nil {
		return err
	}
	var have []string
	if err := json.Unmarshal(res, &have); err != nil {
		return fmt.Errorf("deluge: decode labels: %w", err)
	}
	exists := false
	for _, l := range have {
		exists = exists || l == label
	}
	if !exists {
		_, err := c.call(ctx, "label.add", label)
		var re *RPCError
		// "Label already exists" means it was created concurrently.
		if err != nil && (!errors.As(err, &re) || !strings.Contains(strings.ToLower(re.Message), "already exists")) {
			return err
		}
	}
	c.mu.Lock()
	c.labels[label] = true
	c.mu.Unlock()
	return nil
}

var labelBad = regexp.MustCompile(`[^a-z0-9_.-]`)

// sanitize makes s a Label plugin ID: lower case letters, digits and "_", ".", "-".
func sanitize(s string) string {
	return labelBad.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
}

// Deluge gives a torrent one label. It carries the most specific tag of the request (the
// series tag, else the only tag), else the category.
func labelFor(req client.AddRequest) string {
	label := ""
	for _, t := range req.Tags {
		if t = sanitize(t); t != "" && (label == "" || label == client.Tag) {
			label = t
		}
	}
	if label == "" {
		label = sanitize(req.Category)
	}
	return label
}

var seriesLabel = regexp.MustCompile(`^` + client.Tag + `-[0-9]+$`)

// tagsOf lists the tags a label stands for: itself and, for a series label ("mimamori-12"),
// the general client.Tag too, as the dispatcher adds both to every torrent.
func tagsOf(label string) []string {
	switch {
	case label == "":
		return nil
	case seriesLabel.MatchString(label):
		return []string{client.Tag, label}
	}
	return []string{label}
}

func containsTag(tags []string, tag string) bool {
	for _, t := range tags {
		if strings.EqualFold(t, tag) {
			return true
		}
	}
	return false
}

// isStopped reports the one state of a paused torrent. Queued, Checking and the others count
// as not stopped: a queued torrent starts by itself.
func isStopped(state string) bool { return state == "Paused" }

// mapState folds Deluge's states (Allocating, Checking, Downloading, Seeding, Paused, Error,
// Queued, Moving) into ours. Progress decides "completed" so that paused, queued and checking
// torrents that are done count as done.
func mapState(state string, progress float64) client.State {
	switch {
	case state == "Error":
		return client.StateFailed
	case state == "Moving":
		// The files are still being moved: not completed until the move has finished.
		return client.StateDownloading
	case progress >= 100 || state == "Seeding":
		return client.StateCompleted
	case state == "Downloading":
		return client.StateDownloading
	}
	return client.StateQueued
}

// call performs one JSON-RPC call, logging in first when there is no session and again when
// Deluge answers "Not authenticated" (expired session).
func (c *Client) call(ctx context.Context, method string, params ...any) (json.RawMessage, error) {
	if c.base == "" {
		return nil, ErrNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seen := c.sessionGen()
	if !c.hasSession() {
		if err := c.relogin(ctx, seen); err != nil {
			return nil, err
		}
		seen = c.sessionGen()
	}
	res, err := c.rpc(ctx, method, params)
	var re *RPCError
	if errors.As(err, &re) && re.notAuthenticated() {
		if err := c.relogin(ctx, seen); err != nil {
			return nil, err
		}
		res, err = c.rpc(ctx, method, params)
	}
	return res, err
}

func (c *Client) sessionGen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

func (c *Client) hasSession() bool {
	u, err := url.Parse(c.base)
	if err != nil {
		return false
	}
	return len(c.http.Jar.Cookies(u)) > 0
}

// relogin logs in unless another request already did since the caller saw session generation
// seen: concurrent requests that find no or an expired session share one login instead of
// each starting a new session.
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

// login authenticates (auth.login sets the _session_id cookie) and makes sure the Web UI is
// connected to a daemon.
func (c *Client) login(ctx context.Context) error {
	pass, err := c.password(ctx)
	if err != nil {
		return err
	}
	res, err := c.rpc(ctx, "auth.login", []any{pass})
	if err != nil {
		return err
	}
	var ok bool
	if json.Unmarshal(res, &ok) != nil || !ok {
		return ErrLogin
	}
	return c.connect(ctx)
}

// connect connects the Web UI to the configured (or first) daemon unless it is connected.
func (c *Client) connect(ctx context.Context) error {
	res, err := c.rpc(ctx, "web.connected", nil)
	if err != nil {
		return err
	}
	var connected bool
	if json.Unmarshal(res, &connected) == nil && connected {
		return nil
	}
	res, err = c.rpc(ctx, "web.get_hosts", nil)
	if err != nil {
		return err
	}
	var hosts [][]any
	if err := json.Unmarshal(res, &hosts); err != nil {
		return fmt.Errorf("deluge: decode hosts: %w", err)
	}
	id, err := pickHost(hosts, c.daemon)
	if err != nil {
		return err
	}
	if _, err := c.rpc(ctx, "web.connect", []any{id}); err != nil {
		return err
	}
	return nil
}

// pickHost returns the ID of the daemon host to connect to: the one named by want (ID,
// "host:port" or host name), else the first.
func pickHost(hosts [][]any, want string) (string, error) {
	for _, h := range hosts {
		if len(h) < 3 {
			continue
		}
		id, _ := h[0].(string)
		host, _ := h[1].(string)
		port := ""
		switch p := h[2].(type) {
		case float64:
			port = strconv.Itoa(int(p))
		case string:
			port = p
		}
		if want == "" || want == id || want == host || want == host+":"+port {
			return id, nil
		}
	}
	if want != "" {
		return "", fmt.Errorf("deluge: the daemon %q is not among the Web UI's hosts (Connection Manager)", want)
	}
	return "", errors.New("deluge: the Web UI has no daemon host to connect to (Connection Manager)")
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
}

// rpc posts one call to /json. It does not log in.
func (c *Client) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(map[string]any{"method": method, "params": params, "id": c.id.Add(1)})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("deluge: %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("deluge: %s: read body: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &APIError{Status: resp.StatusCode, Body: snippet(data)}
	}
	var r rpcResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("deluge: %s: decode answer: %w", method, err)
	}
	if r.Error != nil {
		return nil, &RPCError{Method: method, Message: r.Error.Message, Code: r.Error.Code}
	}
	return r.Result, nil
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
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
