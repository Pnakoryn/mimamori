// SPDX-License-Identifier: GPL-3.0-or-later

// Package clienttest is the contract suite for client.DownloadClient. An adapter's test
// builds its client against a fake of the client's API (an httptest server that keeps the
// torrents it is given, no network) for each Scenario and calls Run:
//
//	func TestContract(t *testing.T) {
//		clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime",
//			New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient { ... }})
//	}
//
// The suite checks the contract documented on client.DownloadClient. It only adds
// self-generated torrents without trackers, tagged and categorised "mimamori-contract", and
// removes them again.
package clienttest

import (
	"context"
	"crypto/sha1" //nolint:gosec // BitTorrent v1 info hashes are SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

// Scenario is the state of the fake client a DownloadClient is built against.
type Scenario int

// Scenarios.
const (
	// Normal: the credentials are accepted and the fake starts without torrents.
	Normal Scenario = iota
	// BadCredentials: every login is rejected.
	BadCredentials
)

// Harness adapts a download client to the suite.
type Harness struct {
	// New builds the client under test against a fresh fake in the scenario.
	New func(t *testing.T, sc Scenario) client.DownloadClient
	// SaveRoot is a local folder covered by the client's path mapping, so that save paths
	// are translated on the way in and back on the way out.
	SaveRoot string
	// Secrets are the credential values the client was built with; they must not appear in
	// any error or in the formatted client.
	Secrets []string
	// Log, when set, captured what the adapter logged (pass Log.Logger() as Deps.Log); the
	// suite checks it for the secrets too.
	Log *providertest.Log
	// NoCredentials skips the "bad credentials" case, for a client that runs in this process
	// and has no login (the embedded engine). New is never called with BadCredentials then.
	NoCredentials bool
}

// Tag and category of the suite's torrents.
const (
	Tag      = "mimamori-contract"
	Category = "mimamori-contract"
)

var hexHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// TestTorrent returns a tracker-less single-file .torrent named name and its info hash.
// Nothing can be downloaded with it: there is no tracker and no peer has the data.
func TestTorrent(name string) (file []byte, hash string) {
	payload := []byte(strings.Repeat("x", 1024))
	piece := sha1.Sum(payload) //nolint:gosec // see import
	info := fmt.Sprintf("d6:lengthi%de4:name%d:%s12:piece lengthi16384e6:pieces20:%se", len(payload), len(name), name, piece[:])
	sum := sha1.Sum([]byte(info)) //nolint:gosec // see import
	return []byte("d10:created by17:mimamori-contract4:info" + info + "e"), hex.EncodeToString(sum[:])
}

// Magnet returns a magnet link without trackers for hash.
func Magnet(hash, name string) string { return "magnet:?xt=urn:btih:" + hash + "&dn=" + name }

// Run runs the contract suite.
func Run(t *testing.T, h Harness) {
	t.Helper()
	t.Cleanup(func() {
		if h.Log != nil {
			providertest.NoSecretsIn(t, h.Secrets, "the log", h.Log.String())
		}
	})
	ctx := context.Background()
	caps := func(t *testing.T, c client.DownloadClient) client.Capabilities {
		t.Helper()
		cc, ok := client.CapabilitiesOf(c)
		if !ok {
			t.Fatalf("%T does not implement client.Capable", c)
		}
		return cc
	}
	savePath := h.SaveRoot + "/mimamori-contract"
	// add adds a torrent the way the capabilities allow and returns its hash.
	add := func(t *testing.T, c client.DownloadClient, name string, paused bool) string {
		t.Helper()
		cc := caps(t, c)
		file, hash := TestTorrent(name)
		req := client.AddRequest{SavePath: savePath, InfoHash: hash, Paused: paused, Tags: []string{Tag}}
		switch {
		case cc.Magnet && !paused:
			req.Magnet = Magnet(hash, name)
		case cc.TorrentFile:
			req.TorrentFile = file
		default:
			t.Skip("the client accepts neither magnets nor .torrent files; the suite cannot add one")
		}
		if cc.Category {
			req.Category = Category
		}
		if err := c.Add(ctx, req); err != nil {
			t.Fatalf("Add %s: %v", name, err)
		}
		return hash
	}
	find := func(t *testing.T, c client.DownloadClient, tag, hash string) (client.Torrent, bool) {
		t.Helper()
		ts, err := c.List(ctx, tag)
		if err != nil {
			t.Fatalf("List(%q): %v", tag, err)
		}
		CheckTorrents(t, ts)
		for _, tr := range ts {
			if tr.Hash == hash {
				return tr, true
			}
		}
		return client.Torrent{}, false
	}

	t.Run("identity", func(t *testing.T) {
		c := h.New(t, Normal)
		cc := caps(t, c)
		ic, ok := c.(client.IncompleteDirClient)
		if cc.IncompleteDir != (ok && ic.SupportsIncompleteDir()) {
			t.Errorf("capability IncompleteDir = %v, but SupportsIncompleteDir is implemented: %v", cc.IncompleteDir, ok)
		}
		if !cc.Magnet && !cc.TorrentURL && !cc.TorrentFile {
			t.Error("the client accepts no way of naming a torrent")
		}
		providertest.NoSecrets(t, h.Secrets, "the client", c)
	})

	t.Run("add and list", func(t *testing.T) {
		c := h.New(t, Normal)
		cc := caps(t, c)
		hash := add(t, c, "contract-add.bin", false)
		tr, ok := find(t, c, Tag, hash)
		if !ok {
			t.Fatalf("the added torrent %s is not listed with tag %q", hash, Tag)
		}
		if tr.SavePath != savePath {
			t.Errorf("SavePath = %q, want the local path %q back", tr.SavePath, savePath)
		}
		if cc.Tags && !slices.Contains(tr.Tags, Tag) {
			t.Errorf("Tags = %v, want %q among them", tr.Tags, Tag)
		}
		if cc.Category && tr.Category != Category {
			t.Errorf("Category = %q, want %q", tr.Category, Category)
		}
		if _, ok := find(t, c, "", hash); !ok {
			t.Error("the added torrent is not listed without a tag")
		}
		if cc.Tags {
			if _, ok := find(t, c, Tag+"-other", hash); ok {
				t.Error("the torrent is listed under a tag it does not carry")
			}
		}
	})

	// The client answers "duplicate": the torrent is there before the add. The add must leave
	// it alone (never remove it) and either fail or adopt it with the request's tag, in both
	// add modes.
	t.Run("duplicate", func(t *testing.T) {
		for _, paused := range []bool{false, true} {
			c := h.New(t, Normal)
			cc := caps(t, c)
			if paused && !cc.StoppedAdd {
				continue
			}
			file, hash := TestTorrent("contract-duplicate.bin")
			// The existing torrent carries no tag, so a duplicate add that succeeds
			// without labelling it is caught.
			req := client.AddRequest{SavePath: savePath, InfoHash: hash}
			switch {
			case cc.TorrentFile:
				req.TorrentFile = file
			case cc.Magnet:
				req.Magnet = Magnet(hash, "contract-duplicate.bin")
			default:
				t.Skip("the client accepts neither magnets nor .torrent files")
			}
			if cc.Category {
				req.Category = Category
			}
			if err := c.Add(ctx, req); err != nil {
				t.Fatalf("Add the existing torrent: %v", err)
			}
			req.Paused = paused
			req.Tags = []string{Tag}
			err := c.Add(ctx, req)
			tr, ok := find(t, c, "", hash)
			switch {
			case !ok:
				t.Errorf("paused=%v: the existing torrent is gone after a duplicate add (error: %v)", paused, err)
			case err == nil && cc.Tags && !slices.Contains(tr.Tags, Tag):
				t.Errorf("paused=%v: a duplicate add succeeded without labelling the torrent", paused)
			}
		}
	})

	t.Run("stopped add", func(t *testing.T) {
		c := h.New(t, Normal)
		if !caps(t, c).StoppedAdd {
			file, hash := TestTorrent("contract-stopped.bin")
			if err := c.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: savePath, Paused: true}); err == nil {
				t.Error("a Paused add succeeded without the StoppedAdd capability")
			}
			return
		}
		hash := add(t, c, "contract-stopped.bin", true)
		tr, ok := find(t, c, "", hash)
		switch {
		case !ok:
			t.Fatal("the stopped torrent is not listed")
		case !tr.Stopped:
			t.Errorf("the torrent added Paused is listed running (%s / %s)", tr.State, tr.ClientState)
		}
	})

	t.Run("file selection", func(t *testing.T) {
		c := h.New(t, Normal)
		sel, ok := client.SelectorOf(c)
		if caps(t, c).FileSelection != ok {
			t.Fatal("the capability FileSelection is declared without a client.FileSelector")
		}
		if !ok {
			return
		}
		hash := add(t, c, "contract-files.bin", true)
		selected := func() bool {
			t.Helper()
			files, err := sel.FileList(ctx, hash)
			if err != nil || len(files) != 1 {
				t.Fatalf("FileList = %v, %v; want the one file", files, err)
			}
			return files[0].Selected
		}
		files, err := sel.FileList(ctx, hash)
		if err != nil || len(files) != 1 || !files[0].Selected {
			t.Fatalf("FileList = %v, %v; want the one file, selected", files, err)
		}
		if err := sel.SelectFiles(ctx, hash, nil, []int{files[0].Index}); err != nil || selected() {
			t.Errorf("leaving the file out: %v, still selected: %v", err, selected())
		}
		if err := sel.SelectFiles(ctx, hash, []int{files[0].Index}, nil); err != nil || !selected() {
			t.Errorf("selecting the file: %v, selected: %v", err, selected())
		}
		if err := sel.Retag(ctx, hash, []string{Tag + "-new"}, []string{Tag}); err != nil {
			t.Fatalf("Retag: %v", err)
		}
		if _, old := find(t, c, Tag, hash); old {
			t.Error("the removed tag is still there")
		}
		if err := sel.Start(ctx, hash); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if tr, ok := find(t, c, Tag+"-new", hash); !ok || tr.Stopped {
			t.Errorf("after Start: listed with the new tag %v, stopped %v", ok, tr.Stopped)
		}
	})

	t.Run("remove", func(t *testing.T) {
		c := h.New(t, Normal)
		hash := add(t, c, "contract-remove.bin", false)
		if err := c.Remove(ctx, hash, true); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if _, ok := find(t, c, "", hash); ok {
			t.Fatal("the removed torrent is still listed")
		}
		if err := c.Remove(ctx, hash, false); err != nil {
			t.Fatalf("removing a torrent the client no longer has: %v", err)
		}
	})

	t.Run("bad credentials", func(t *testing.T) {
		if h.NoCredentials {
			t.Skip("the client has no login")
		}
		c := h.New(t, BadCredentials)
		_, err := c.List(ctx, Tag)
		if !errors.Is(err, provider.ErrUnauthorized) {
			t.Fatalf("List with rejected credentials gave %v, want provider.ErrUnauthorized", err)
		}
		file, hash := TestTorrent("contract-denied.bin")
		addErr := c.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: savePath, Tags: []string{Tag}})
		if !errors.Is(addErr, provider.ErrUnauthorized) {
			t.Errorf("Add with rejected credentials gave %v, want provider.ErrUnauthorized", addErr)
		}
		providertest.NoSecrets(t, h.Secrets, "the error", err, addErr)
	})

	t.Run("cancelled", func(t *testing.T) {
		c := h.New(t, Normal)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := c.List(cctx, Tag); !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled context gave %v, want an error wrapping context.Canceled", err)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		c := h.New(t, Normal)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = c.List(ctx, Tag)
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent listings: %v", err)
		}
	})
}

// CheckTorrents checks listed torrents against the contract.
func CheckTorrents(t *testing.T, ts []client.Torrent) {
	t.Helper()
	valid := []client.State{client.StateQueued, client.StateDownloading, client.StateCompleted, client.StateStalled, client.StateFailed}
	for _, tr := range ts {
		switch {
		case !hexHash.MatchString(tr.Hash):
			t.Errorf("torrent %q has hash %q, want 40 lower-case hex digits", tr.Name, tr.Hash)
		case !slices.Contains(valid, tr.State):
			t.Errorf("torrent %s has state %q", tr.Hash, tr.State)
		case tr.Progress < 0 || tr.Progress > 1:
			t.Errorf("torrent %s has progress %v", tr.Hash, tr.Progress)
		case tr.ETA < 0 || tr.Seeds < 0 || tr.Downloaded < 0:
			t.Errorf("torrent %s has negative numbers: %+v", tr.Hash, tr)
		}
	}
}
