// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"context"
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

const testMagnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=x"

// testTorrentFile returns a tracker-less .torrent file and its info hash.
func testTorrentFile(name string) ([]byte, string) {
	payload := []byte(strings.Repeat("x", 1024))
	piece := sha1.Sum(payload) //nolint:gosec // see import
	info := fmt.Sprintf("d6:lengthi%de4:name%d:%s12:piece lengthi16384e6:pieces20:%se", len(payload), len(name), name, piece[:])
	sum := sha1.Sum([]byte(info)) //nolint:gosec // see import
	return []byte("d10:created by4:test4:info" + info + "e"), hex.EncodeToString(sum[:])
}

func fastStop(c *Client) *Client {
	c.stopWait, c.stopPoll = 300*time.Millisecond, time.Millisecond
	return c
}

// A stopped add of a .torrent file on every combination of version and honoured field:
// the file is uploaded (no link for qBittorrent to fetch), both fields are sent, the torrent
// is stopped through the version's endpoint and Add returns once it is listed stopped.
func TestStoppedAdd(t *testing.T) {
	for _, tc := range []struct {
		name, api, honour string
		transient         int
		stopPath          string
	}{
		{"5.x ignores paused, honours stopped", "2.11.4", "stopped", 0, "/api/v2/torrents/stop"},
		{"5.x honours stopped, checkingResumeData first", "2.11.4", "stopped", 3, "/api/v2/torrents/stop"},
		{"5.x honours neither", "2.11.4", "", 0, "/api/v2/torrents/stop"},
		{"4.x honours paused", "2.9.3", "paused", 0, "/api/v2/torrents/pause"},
		{"4.x honours neither", "2.9.3", "", 1, "/api/v2/torrents/pause"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.api, f.honour, f.transient = tc.api, tc.honour, tc.transient
			c := fastStop(newClient(t, f))
			file, hash := testTorrentFile("canary.bin")
			err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, InfoHash: strings.ToUpper(hash),
				SavePath: "/mnt/anime/.mimamori-canary", Paused: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := f.torrents[hash]; got != f.stoppedState() {
				t.Errorf("state = %q, want %q", got, f.stoppedState())
			}
			form := f.added[0]
			if _, ok := form["urls"]; ok || string(f.uploads[hash]) != string(file) {
				t.Errorf("form %v: the .torrent file must be uploaded, not linked", form)
			}
			if form["paused"] != "true" || form["stopped"] != "true" {
				t.Errorf("form %v: want paused and stopped", form)
			}
			if len(f.stops) == 0 || f.stops[0] != tc.stopPath+" "+hash {
				t.Errorf("stop requests %v, want %s first", f.stops, tc.stopPath)
			}
			if slices.ContainsFunc(f.stops, func(s string) bool { return !strings.HasPrefix(s, tc.stopPath) }) {
				t.Errorf("stop requests %v use the wrong endpoint after the first", f.stops)
			}
		})
	}
}

// A torrent qBittorrent never stops is an error wrapping client.ErrNotStopped that names
// the state, after stop requests on every check.
func TestStoppedAddNeverStopped(t *testing.T) {
	f := newFake()
	f.api, f.stopNoop = "2.11.4", true
	c := fastStop(newClient(t, f))
	file, hash := testTorrentFile("canary.bin")
	err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, InfoHash: hash, Paused: true})
	if !errors.Is(err, client.ErrNotStopped) || !strings.Contains(err.Error(), "queuedDL") {
		t.Fatalf("err = %v, want ErrNotStopped naming queuedDL", err)
	}
	if len(f.stops) < 2 {
		t.Errorf("stop requests %v, want one per check", f.stops)
	}
}

// A torrent that never shows up is not stopped either.
func TestStoppedAddNeverListed(t *testing.T) {
	f := newFake()
	f.lose = true
	c := fastStop(newClient(t, f))
	err := c.Add(context.Background(), client.AddRequest{Magnet: "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20), Paused: true})
	if !errors.Is(err, client.ErrNotStopped) || !strings.Contains(err.Error(), "not listed") {
		t.Fatalf("err = %v", err)
	}
}

// A stopped add of a URL fetches the .torrent and uploads it; a file whose info hash is not
// the release's is not added at all.
func TestStoppedAddFetchesURL(t *testing.T) {
	file, hash := testTorrentFile("release.mkv")
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("SID"); err == nil {
			t.Error("the qBittorrent session cookie went to the torrent source")
		}
		if r.URL.Path != "/download/1.torrent" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(file)
	}))
	t.Cleanup(src.Close)

	f := newFake()
	f.api, f.honour = "2.11.4", "stopped"
	c := fastStop(newClient(t, f))
	ctx := context.Background()
	if err := c.Add(ctx, client.AddRequest{URL: src.URL + "/download/1.torrent", InfoHash: hash, Paused: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.added[0]["urls"]; ok || f.uploads[hash] == nil || f.torrents[hash] != "stoppedDL" {
		t.Errorf("form %v, state %q: want the fetched file uploaded and stopped", f.added[0], f.torrents[hash])
	}

	err := c.Add(ctx, client.AddRequest{URL: src.URL + "/download/1.torrent", InfoHash: strings.Repeat("cd", 20), Paused: true})
	if err == nil || !strings.Contains(err.Error(), "not added") || len(f.added) != 1 {
		t.Fatalf("err = %v, adds %d: a mismatching file must not be added", err, len(f.added))
	}
	if err := c.Add(ctx, client.AddRequest{URL: src.URL + "/missing", Paused: true}); err == nil || len(f.added) != 1 {
		t.Fatalf("err = %v: a failed fetch must not fall back to the link", err)
	}
}

// Adds that are not stopped stay as they were: the link goes to qBittorrent and nothing is
// waited for or stopped.
func TestRunningAddIsNotStopped(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	if err := c.Add(context.Background(), client.AddRequest{URL: "https://nyaa.example/1.torrent"}); err != nil {
		t.Fatal(err)
	}
	if f.added[0]["urls"] != "https://nyaa.example/1.torrent" || len(f.stops) != 0 {
		t.Errorf("form %v, stops %v", f.added[0], f.stops)
	}
}

func TestInfoHash(t *testing.T) {
	file, hash := testTorrentFile("a.bin")
	if got, err := InfoHash(file); err != nil || got != hash {
		t.Fatalf("InfoHash = %q, %v; want %q", got, err, hash)
	}
	for _, bad := range []string{"", "le", "d4:infoi1ee", "d3:fooi1ee", "d4:info", "d99:x", "d4:infod6:lengthi1e"} {
		if _, err := InfoHash([]byte(bad)); err == nil {
			t.Errorf("InfoHash(%q) succeeded", bad)
		}
	}
}

func TestMagnetHash(t *testing.T) {
	h := strings.Repeat("ab", 20)
	b32 := "VOV2XK5LVOV2XK5LVOV2XK5LVOV2XK5L" // base32 of 20 bytes 0xab
	for _, m := range []string{"magnet:?xt=urn:btih:" + strings.ToUpper(h), "magnet:?dn=x&xt=urn:btih:" + b32} {
		if got, err := magnetHash(m); err != nil || got != h {
			t.Errorf("magnetHash(%q) = %q, %v", m, got, err)
		}
	}
	for _, bad := range []string{"https://x/1.torrent", "magnet:?xt=urn:btmh:1220aa", "magnet:?xt=urn:btih:zz"} {
		if _, err := magnetHash(bad); err == nil {
			t.Errorf("magnetHash(%q) succeeded", bad)
		}
	}
}

func TestInfoHashRefusesDeepNesting(t *testing.T) {
	deep := []byte("d4:info" + strings.Repeat("l", 5_000_000) + "e")
	if _, err := InfoHash(deep); err == nil {
		t.Error("deeply nested body accepted")
	}
}
