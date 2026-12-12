// SPDX-License-Identifier: GPL-3.0-or-later

package deluge

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"sync"

	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
)

// fake is a minimal Deluge 2 Web UI: /json with sessions, a daemon connection, the Label
// plugin and torrents that live in memory.
type fake struct {
	mu sync.Mutex

	password  string
	sid       string // the valid session id; empty: nobody is logged in
	logins    int
	connected bool
	connects  []string // host IDs web.connect was called with
	hosts     [][]any
	calls     []string // every method called, in order
	badPass   bool     // every login answers false

	plugins     []string
	labels      []string
	torrents    map[string]*fakeTorrent
	ignorePause bool // add_paused is ignored and pausing does nothing

	failSetLabel bool   // label.set_torrent fails
	removes      []bool // the remove_data flag of every core.remove_torrent
}

type fakeTorrent struct {
	name, state, location, label string
	progress                     float64
}

func newFake() *fake {
	return &fake{password: "secret", plugins: []string{"Label"},
		hosts:    [][]any{{"host1", "127.0.0.1", 58846, "Online"}},
		torrents: map[string]*fakeTorrent{}}
}

func (f *fake) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sid, f.connected = "", false
}

func (f *fake) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

type rpcReq struct {
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
	ID     int               `json:"id"`
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/json" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req rpcReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req.Method)
	reply := func(result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "result": result, "error": nil})
	}
	fail := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": req.ID, "result": nil, "error": map[string]any{"message": msg, "code": code}})
	}
	str := func(i int) string {
		var s string
		if i < len(req.Params) {
			_ = json.Unmarshal(req.Params[i], &s)
		}
		return s
	}

	if req.Method == "auth.login" {
		if f.badPass || str(0) != f.password {
			reply(false)
			return
		}
		f.logins++
		f.sid = "sid" + string(rune('a'+f.logins))
		http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: f.sid, Path: "/"})
		reply(true)
		return
	}
	if c, err := r.Cookie("_session_id"); err != nil || f.sid == "" || c.Value != f.sid {
		fail(1, "Not authenticated")
		return
	}
	switch req.Method {
	case "web.connected":
		reply(f.connected)
	case "web.get_hosts":
		reply(f.hosts)
	case "web.connect":
		f.connects = append(f.connects, str(0))
		f.connected = true
		reply(nil)
	case "daemon.info":
		reply("2.1.1")
	case "core.get_enabled_plugins":
		reply(f.plugins)
	case "label.get_labels":
		reply(f.labels)
	case "label.add":
		if slices.Contains(f.labels, str(0)) {
			fail(4, "Label already exists")
			return
		}
		f.labels = append(f.labels, str(0))
		reply(nil)
	case "label.set_torrent":
		t := f.torrents[str(0)]
		if t == nil {
			fail(4, "Unknown Torrent")
			return
		}
		if f.failSetLabel {
			fail(4, "label.set_torrent failed")
			return
		}
		if !slices.Contains(f.labels, str(1)) {
			fail(4, "Unknown Label")
			return
		}
		t.label = str(1)
		reply(nil)
	case "core.add_torrent_file", "core.add_torrent_magnet":
		var opts struct {
			Paused   bool   `json:"add_paused"`
			Location string `json:"download_location"`
		}
		_ = json.Unmarshal(req.Params[len(req.Params)-1], &opts)
		var hash, name string
		if req.Method == "core.add_torrent_file" {
			raw, err := base64.StdEncoding.DecodeString(str(1))
			if err != nil {
				fail(4, "bad base64")
				return
			}
			hash, _ = torrentfile.InfoHash(raw)
			name = str(0)
		} else {
			hash, _ = torrentfile.MagnetHash(str(0))
			name = hash
		}
		if _, ok := f.torrents[hash]; ok {
			reply(nil)
			return
		}
		state := "Downloading"
		if opts.Paused && !f.ignorePause {
			state = "Paused"
		}
		f.torrents[hash] = &fakeTorrent{name: name, state: state, location: opts.Location}
		reply(hash)
	case "core.pause_torrents", "core.pause_torrent":
		var ids []string
		_ = json.Unmarshal(req.Params[0], &ids)
		for _, id := range ids {
			if t := f.torrents[id]; t != nil && !f.ignorePause {
				t.state = "Paused"
			}
		}
		reply(nil)
	case "core.force_recheck":
		var ids []string
		_ = json.Unmarshal(req.Params[0], &ids)
		for _, id := range ids {
			if t := f.torrents[id]; t != nil {
				t.state = "Checking"
			}
		}
		reply(nil)
	case "core.get_torrent_status":
		if t := f.torrents[str(0)]; t != nil {
			reply(t.status())
		} else {
			reply(map[string]any{})
		}
	case "core.get_torrents_status":
		out := map[string]any{}
		for h, t := range f.torrents {
			out[h] = t.status()
		}
		reply(out)
	case "core.remove_torrent":
		if f.torrents[str(0)] == nil {
			fail(4, "InvalidTorrentError: torrent_id "+str(0)+" not in session")
			return
		}
		var withData bool
		if len(req.Params) > 1 {
			_ = json.Unmarshal(req.Params[1], &withData)
		}
		f.removes = append(f.removes, withData)
		delete(f.torrents, str(0))
		reply(true)
	default:
		fail(2, "Unknown method "+req.Method)
	}
}

func (t *fakeTorrent) status() map[string]any {
	m := map[string]any{"name": t.name, "state": t.state, "progress": t.progress,
		"download_location": t.location, "save_path": t.location, "num_seeds": 0, "eta": 0, "total_done": 0}
	if t.label != "" {
		m["label"] = t.label
	}
	return m
}
