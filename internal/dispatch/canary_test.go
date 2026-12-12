// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
)

var canaryHash = strings.Repeat("ab", 20)

// fastCanary allows picks, so that the pick path stays tested while production refuses them.
var fastCanary = CanaryOptions{Wait: 200 * time.Millisecond, Poll: time.Millisecond, AllowPicks: true}

func canaryPick() CanaryTarget {
	return CanaryTarget{SeriesID: 1, InfoHash: strings.ToUpper(canaryHash), Title: "[Grp] Show One - 03",
		Link: "https://nyaa.si/download/" + canaryHash + ".torrent"}
}

func failedChecks(res *CanaryResult) []string {
	var out []string
	for _, c := range res.Checks {
		if !c.OK {
			out = append(out, c.Name+": "+c.Detail)
		}
	}
	return out
}

// A canary of a pick is added stopped, tagged and categorised mimamori-canary only, into the
// hidden canary folder, checked, removed with its data, and leaves the store untouched,
// even in dry-run mode.
func TestCanaryPick(t *testing.T) {
	for _, mod := range []func(*Options){nil, func(o *Options) { o.DryRun = true }, func(o *Options) { o.Queue = true }} {
		e := setup(t, mod)
		res, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
		if err != nil {
			t.Fatal(err)
		}
		if !res.OK {
			t.Fatalf("canary failed: %v", failedChecks(res))
		}
		if len(e.fc.adds) != 1 {
			t.Fatalf("adds = %d, want 1", len(e.fc.adds))
		}
		req := e.fc.adds[0]
		want := filepath.Join(e.root, CanaryFolder, "Show One")
		if req.SavePath != want || !req.Paused || req.Category != CanaryTag || !slices.Equal(req.Tags, []string{CanaryTag}) {
			t.Errorf("add request = %+v, want stopped in %s with tag and category %s only", req, want, CanaryTag)
		}
		if req.URL == "" {
			t.Errorf("the canary of a pick must go through its .torrent link like Dispatch")
		}
		if res.SeriesFolder != filepath.Join(e.root, "Show One") {
			t.Errorf("series folder = %q", res.SeriesFolder)
		}
		if !slices.Equal(e.fc.removed, []string{canaryHash}) || !e.fc.deleted[0] {
			t.Errorf("removed = %v (files %v), want the canary with its data", e.fc.removed, e.fc.deleted)
		}
		if len(e.fc.torrents) != 0 {
			t.Errorf("torrents left: %v", e.fc.torrents)
		}
		if n := len(e.downloads()); n != 0 {
			t.Errorf("%d download rows written", n)
		}
		if _, err := os.Stat(filepath.Join(e.root, "Show One")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the series folder was created: %v", err)
		}
		if _, err := os.Stat(filepath.Join(e.root, CanaryFolder)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the canary folder is left: %v", err)
		}
	}
}

// The test torrent is a tracker-less .torrent file of its info hash, uploaded (no link)
// stopped into the canary folder itself, also when picks are not allowed.
func TestCanaryTestTorrent(t *testing.T) {
	e := setup(t, nil)
	tt, err := NewTestTorrent()
	if err != nil {
		t.Fatal(err)
	}
	if h, err := qbittorrent.InfoHash(tt.File); err != nil || h != tt.InfoHash || len(tt.InfoHash) != 40 {
		t.Fatalf("test torrent file hashes to %q (%v), want %q", h, err, tt.InfoHash)
	}
	if strings.Contains(string(tt.File), "announce") || strings.Contains(tt.Magnet, "tr=") {
		t.Fatalf("the test torrent has a tracker: %q %q", tt.File, tt.Magnet)
	}
	res, err := e.d.Canary(context.Background(), tt, CanaryOptions{Wait: 200 * time.Millisecond, Poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Source != "test" {
		t.Fatalf("canary %+v: %v", res, failedChecks(res))
	}
	req := e.fc.adds[0]
	if string(req.TorrentFile) != string(tt.File) || req.URL != "" || req.Magnet != "" || req.InfoHash != tt.InfoHash ||
		!req.Paused || req.SavePath != filepath.Join(e.root, CanaryFolder) {
		t.Errorf("add request = %+v", req)
	}
}

// Without AllowPicks a canary refuses every real release, also one dressed up as a test
// torrent (series 0, a magnet or a file of its own), before it touches the client.
func TestCanaryRefusesPicks(t *testing.T) {
	e := setup(t, nil)
	strict := CanaryOptions{Wait: 200 * time.Millisecond, Poll: time.Millisecond}
	tt, err := NewTestTorrent()
	if err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []CanaryTarget{
		canaryPick(),
		{InfoHash: canaryHash, Title: "x", Magnet: "magnet:?xt=urn:btih:" + canaryHash},
		{InfoHash: tt.InfoHash, Title: tt.Title, File: tt.File},
	} {
		if _, err := e.d.Canary(context.Background(), tgt, strict); !errors.Is(err, ErrCanaryPicksDisabled) {
			t.Errorf("target %+v: err = %v, want ErrCanaryPicksDisabled", tgt, err)
		}
	}
	if e.fc.calls() != 0 {
		t.Errorf("the client was called: adds %v", e.fc.adds)
	}
}

// A client that cannot stop the torrent fails the "stopped" check with its reason, and the
// torrent is removed with its data all the same.
func TestCanaryNotStopped(t *testing.T) {
	e := setup(t, nil)
	tt, err := NewTestTorrent()
	if err != nil {
		t.Fatal(err)
	}
	e.fc.addErr = fmt.Errorf("qbittorrent: %w: %s is queuedDL", client.ErrNotStopped, tt.InfoHash)
	res, err := e.d.Canary(context.Background(), tt, fastCanary)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !slices.ContainsFunc(res.Checks, func(c CanaryCheck) bool {
		return c.Name == "stopped" && !c.OK && strings.Contains(c.Detail, "queuedDL")
	}) {
		t.Errorf("checks %+v: want stopped to fail naming queuedDL", res.Checks)
	}
	if !slices.Equal(e.fc.removed, []string{tt.InfoHash}) || !e.fc.deleted[0] {
		t.Errorf("removed %v (files %v), want the test torrent with its data", e.fc.removed, e.fc.deleted)
	}
}

// A release the client holds already is refused: removing it afterwards would remove the
// user's torrent.
func TestCanaryRefusesTorrentInClient(t *testing.T) {
	e := setup(t, nil)
	e.fc.torrents[canaryHash] = client.Torrent{Hash: canaryHash, Tags: []string{"mine"}}
	_, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
	if !errors.Is(err, ErrCanaryConflict) {
		t.Fatalf("err = %v, want ErrCanaryConflict", err)
	}
	if len(e.fc.adds)+len(e.fc.removed) != 0 {
		t.Errorf("adds %v, removed %v: the client was changed", e.fc.adds, e.fc.removed)
	}
}

// Leftovers of an interrupted canary are removed first; a torrent that carries our canary tag
// next to other tags is not ours and stays.
func TestCanaryRemovesOnlyItsLeftovers(t *testing.T) {
	e := setup(t, nil)
	old := strings.Repeat("cd", 20)
	other := strings.Repeat("ef", 20)
	e.fc.torrents[old] = client.Torrent{Hash: old, Tags: []string{CanaryTag}, Category: CanaryTag}
	e.fc.torrents[other] = client.Torrent{Hash: other, Tags: []string{CanaryTag, client.Tag}, Category: "anime"}
	res, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Leftovers, []string{old}) {
		t.Errorf("leftovers = %v, want [%s]", res.Leftovers, old)
	}
	if _, ok := e.fc.torrents[other]; !ok {
		t.Errorf("a torrent that is not a canary was removed")
	}
}

// A client that starts the torrent, saves it elsewhere or drops the tags fails the canary;
// the torrent is removed all the same.
func TestCanaryChecksFail(t *testing.T) {
	cases := map[string]func(*client.Torrent){
		"stopped":             func(t *client.Torrent) { t.Stopped = false },
		"save path":           func(t *client.Torrent) { t.SavePath = "/elsewhere" },
		"tags":                func(t *client.Torrent) { t.Tags = append(t.Tags, client.Tag) },
		"category":            func(t *client.Torrent) { t.Category = "anime" },
		"nothing transferred": func(t *client.Torrent) { t.Downloaded = 1 << 20 },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			e := setup(t, nil)
			e.fc.onAdd = mod
			res, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || !slices.ContainsFunc(res.Checks, func(c CanaryCheck) bool { return c.Name == name && !c.OK }) {
				t.Errorf("checks %+v: want %q to fail", res.Checks, name)
			}
			if len(e.fc.torrents) != 0 {
				t.Errorf("torrent left in the client")
			}
		})
	}
}

// A torrent the client never lists fails "listed"; a failed add is an error, and whatever it
// left is removed.
func TestCanaryNotListedAndAddError(t *testing.T) {
	e := setup(t, nil)
	e.fc.onAdd = func(t *client.Torrent) { t.Tags = nil } // not listed under the canary tag
	res, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Checks[0].Name != "listed" || res.Checks[0].OK {
		t.Errorf("checks = %+v, want listed to fail", res.Checks)
	}
	if !slices.Contains(e.fc.removed, canaryHash) {
		t.Errorf("the unlisted torrent was not removed")
	}

	e = setup(t, nil)
	e.fc.addErr = errors.New("rejected")
	if _, err := e.d.Canary(context.Background(), canaryPick(), fastCanary); err == nil {
		t.Fatal("no error for a rejected add")
	}
	if !slices.Contains(e.fc.removed, canaryHash) {
		t.Errorf("a rejected add was not cleaned up")
	}
}

// A canary folder the client created is removed once empty; one that holds files is reported.
func TestCanaryFolderCleanup(t *testing.T) {
	e := setup(t, nil)
	dir := filepath.Join(e.root, CanaryFolder, "Show One")
	e.fc.onAdd = func(*client.Torrent) { _ = os.MkdirAll(dir, 0o755) }
	res, err := e.d.Canary(context.Background(), canaryPick(), fastCanary)
	if err != nil || !res.OK {
		t.Fatalf("canary: %v %v", err, failedChecks(res))
	}
	if _, err := os.Stat(filepath.Join(e.root, CanaryFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty canary folder left: %v", err)
	}

	e = setup(t, nil)
	dir = filepath.Join(e.root, CanaryFolder, "Show One")
	e.fc.onAdd = func(*client.Torrent) {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "x.mkv"), []byte("x"), 0o644)
	}
	res, err = e.d.Canary(context.Background(), canaryPick(), fastCanary)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !slices.ContainsFunc(res.Checks, func(c CanaryCheck) bool { return c.Name == "folder" && !c.OK }) {
		t.Errorf("checks = %+v, want the folder check to fail", res.Checks)
	}
}

func TestCanaryRejectsBadInput(t *testing.T) {
	e := setup(t, nil)
	if _, err := e.d.Canary(context.Background(), CanaryTarget{SeriesID: 1, InfoHash: "xyz"}, fastCanary); err == nil {
		t.Error("no error for a bad hash")
	}
	tgt := canaryPick()
	tgt.SeriesID = 99
	if _, err := e.d.Canary(context.Background(), tgt, fastCanary); err == nil {
		t.Error("no error for an unknown series")
	}
	if len(e.fc.adds) != 0 {
		t.Error("added despite bad input")
	}
}
