// SPDX-License-Identifier: GPL-3.0-or-later

package qbittorrent

import (
	"slices"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
)

func filesFake() *fake {
	f := newFake()
	f.torrents["h1"] = "stoppedDL"
	// Not in index order, and one index is missing (a padding file).
	f.files = []map[string]any{
		{"index": 3, "name": "B/3.mkv", "priority": 1, "progress": 0},
		{"index": 0, "name": "B/0.mkv", "priority": 1, "progress": 0},
		{"index": 1, "name": "B/1.mkv", "priority": 0, "progress": 0.1},
	}
	return f
}

func TestFileList(t *testing.T) {
	f := filesFake()
	c := newClient(t, f)
	got, err := c.FileList(t.Context(), "h1")
	want := []client.File{{Index: 3, Path: "B/3.mkv", Selected: true}, {Index: 0, Path: "B/0.mkv", Selected: true}, {Index: 1, Path: "B/1.mkv", Progress: 0.1}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("FileList = %v, %v", got, err)
	}
	delete(f.files[1], "index")
	if _, err := c.FileList(t.Context(), "h1"); err == nil {
		t.Error("a list without indexes is accepted")
	}
}

func TestSelectFiles(t *testing.T) {
	f := filesFake()
	f.stale = 2
	c := fastStop(newClient(t, f))
	if err := c.SelectFiles(t.Context(), "h1", []int{1}, []int{0, 3}); err != nil {
		t.Fatal(err)
	}
	want := []string{"/api/v2/torrents/filePrio hash=h1&id=0%7C3&priority=0", "/api/v2/torrents/filePrio hash=h1&id=1&priority=1"}
	if !slices.Equal(f.posted, want) {
		t.Errorf("requests %q", f.posted)
	}
	if f.stale != 0 {
		t.Error("returned while the torrent was still reported complete")
	}

	f.noPrio = true
	if err := c.SelectFiles(t.Context(), "h1", []int{0}, nil); err == nil || !strings.Contains(err.Error(), "did not take effect") {
		t.Errorf("a selection without effect gave %v", err)
	}
}

func TestStartEndpoints(t *testing.T) {
	for api, path := range map[string]string{"2.9.3": "/api/v2/torrents/resume", "2.11.4": "/api/v2/torrents/start"} {
		f := filesFake()
		f.api = api
		if err := newClient(t, f).Start(t.Context(), "h1"); err != nil || !slices.Equal(f.posted, []string{path + " hashes=h1"}) {
			t.Errorf("API %s: %v, requests %q", api, err, f.posted)
		}
	}
}
