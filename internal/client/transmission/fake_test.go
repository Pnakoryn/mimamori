// SPDX-License-Identifier: GPL-3.0-or-later

package transmission

import (
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// fake is a stateful fake Transmission daemon: the session-id handshake, basic auth and the
// RPC methods the adapter uses.
type fake struct {
	user, pass string
	badPass    bool // reject every login

	// ignorePaused makes torrent-add ignore "paused"; the first stubborn torrent-stop calls then
	// change nothing, like a daemon that starts the torrent before the stop applies.
	ignorePaused bool
	stubborn     atomic.Int32
	removed      atomic.Int32 // torrent-remove requests seen

	mu       sync.Mutex
	session  string
	torrents map[string]*fakeTorrent
	order    []string
	rejected atomic.Int32
	// sessions counts 409 answers; tests check that concurrent requests share one handshake.
	sessions atomic.Int32
}

type fakeTorrent struct {
	Hash    string
	Name    string
	Status  int
	Dir     string
	Labels  []string
	Percent float64
	Error   int
}

func newFake() *fake {
	return &fake{user: "admin", pass: "secret", session: "sid-1", torrents: map[string]*fakeTorrent{}}
}

func (f *fake) rotate(id string) {
	f.mu.Lock()
	f.session = id
	f.mu.Unlock()
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/transmission/rpc" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	u, p, ok := r.BasicAuth()
	if f.badPass || (f.user != "" && (!ok || u != f.user || p != f.pass)) {
		f.rejected.Add(1)
		w.Header().Set("WWW-Authenticate", `Basic realm="Transmission"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Transmission-Session-Id") != f.session {
		f.sessions.Add(1)
		w.Header().Set("X-Transmission-Session-Id", f.session)
		w.WriteHeader(http.StatusConflict)
		return
	}
	var req struct {
		Method    string         `json:"method"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, args := "success", map[string]any{}
	switch req.Method {
	case "session-get":
		args = map[string]any{"version": "4.0.5 (fake)", "rpc-version": 17, "download-dir": "/downloads"}
	case "torrent-add":
		result, args = f.add(req.Arguments)
	case "torrent-get":
		args = f.get(req.Arguments)
	case "torrent-stop":
		for _, id := range ids(req.Arguments) {
			if t := f.torrents[id]; t != nil && f.stubborn.Add(-1) < 0 {
				t.Status = statusStopped
			}
		}
	case "torrent-remove":
		f.removed.Add(1)
		for _, id := range ids(req.Arguments) {
			delete(f.torrents, id)
			for i, h := range f.order {
				if h == id {
					f.order = append(f.order[:i], f.order[i+1:]...)
					break
				}
			}
		}
	default:
		result = "method name not recognized"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "arguments": args})
}

func ids(args map[string]any) []string {
	var out []string
	raw, _ := args["ids"].([]any)
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (f *fake) add(args map[string]any) (string, map[string]any) {
	var hash, name string
	switch {
	case args["metainfo"] != nil:
		b, err := base64.StdEncoding.DecodeString(args["metainfo"].(string))
		i := strings.Index(string(b), "4:info")
		if err != nil || i < 0 {
			return "invalid or corrupt torrent file", nil
		}
		sum := sha1.Sum(b[i+6 : len(b)-1]) //nolint:gosec // see import
		hash, name = hex.EncodeToString(sum[:]), "from-file"
	case args["filename"] != nil:
		link, _ := url.Parse(args["filename"].(string))
		xt := strings.TrimPrefix(link.Query().Get("xt"), "urn:btih:")
		if xt == "" {
			return "invalid or corrupt torrent file", nil
		}
		hash, name = strings.ToLower(xt), link.Query().Get("dn")
	default:
		return "no filename or metainfo specified", nil
	}
	key := "torrent-added"
	if _, dup := f.torrents[hash]; dup {
		key = "torrent-duplicate"
	} else {
		t := &fakeTorrent{Hash: hash, Name: name, Status: statusDownloading}
		if paused, _ := args["paused"].(bool); paused && !f.ignorePaused {
			t.Status = statusStopped
		}
		t.Dir, _ = args["download-dir"].(string)
		if ls, ok := args["labels"].([]any); ok {
			for _, l := range ls {
				t.Labels = append(t.Labels, l.(string))
			}
		}
		f.torrents[hash] = t
		f.order = append(f.order, hash)
	}
	return "success", map[string]any{key: map[string]any{"hashString": hash, "name": name}}
}

func (f *fake) get(args map[string]any) map[string]any {
	want := ids(args)
	out := []map[string]any{}
	for _, h := range f.order {
		t := f.torrents[h]
		if len(want) > 0 && !slices.Contains(want, h) {
			continue
		}
		out = append(out, map[string]any{"hashString": t.Hash, "name": t.Name, "status": t.Status,
			"percentDone": t.Percent, "downloadDir": t.Dir, "peersSendingToUs": 0, "eta": -1,
			"labels": append([]string{}, t.Labels...), "error": t.Error, "isStalled": false, "downloadedEver": 0})
	}
	return map[string]any{"torrents": out}
}
