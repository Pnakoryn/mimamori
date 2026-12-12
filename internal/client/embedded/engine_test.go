// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
)

func TestAddProgressRemove(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, payload := seeder(t, "episode-01.mkv", 3<<19)
	o := testOptions(t)
	// 1 MiB/s with a burst of 1 MiB: a 1.5 MiB download shows progress in between for half a second.
	o.DownloadLimit = 1 << 20
	save := t.TempDir() // before the engine: cleanups run last in, first out
	leech := open(t, o)
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save,
		Tags: []string{"mimamori", "mimamori-1"}, Category: "anime"}); err != nil {
		t.Fatal(err)
	}
	if ts, _ := leech.List(ctx, "mimamori-2"); len(ts) != 0 {
		t.Fatalf("listed under a tag it does not carry: %+v", ts)
	}
	tr, ok := get(t, leech, hash)
	if !ok || tr.SavePath != save || tr.Category != "anime" || tr.Name != "episode-01.mkv" {
		t.Fatalf("after Add: %+v (listed %v)", tr, ok)
	}
	if err := leech.AddPeer(hash, seed.Addr()); err != nil {
		t.Fatal(err)
	}
	// Progress can show before the seeder counts as connected (Seeds 0, or no active peer yet, so
	// "stalled"), when the peer connection is slow under load. Both are real but transient, so
	// sample the first moment with partial progress and the seed counted.
	mid := waitFor(t, leech, hash, "partial progress with the seed connected", func(tr client.Torrent) bool {
		return tr.Progress > 0 && tr.Progress < 1 && tr.Seeds == 1
	})
	if mid.State != client.StateDownloading || mid.Seeds != 1 {
		t.Errorf("while downloading: state %s, %d seeds", mid.State, mid.Seeds)
	}
	done := waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	got, err := os.ReadFile(filepath.Join(save, "episode-01.mkv"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file differs from the seeder's (err %v)", err)
	}
	if done.Downloaded < int64(len(payload)) {
		t.Errorf("Downloaded = %d, want at least %d", done.Downloaded, len(payload))
	}
	if entries, _ := os.ReadDir(save); len(entries) != 1 {
		t.Errorf("the save path holds %d entries, want only the file (no part files)", len(entries))
	}
	if err := leech.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := get(t, leech, hash); ok {
		t.Fatal("still listed after Remove")
	}
	if _, err := os.Stat(filepath.Join(save, "episode-01.mkv")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file still there after Remove with deleteFiles: %v", err)
	}
	if rows, _ := o.Store.ListEmbeddedTorrents(ctx, "embedded"); len(rows) != 0 {
		t.Errorf("the removed torrent is still stored: %+v", rows)
	}
	if err := leech.Remove(ctx, hash, true); err != nil {
		t.Errorf("removing an unknown torrent: %v", err)
	}
}

// A multi-file torrent lands in a folder named after it, and Remove deletes the folder.
func TestMultiFileTorrent(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	folder := filepath.Join(src, "Show - Batch")
	payloads := map[string][]byte{}
	for i, name := range []string{"Show - 01.mkv", "Show - 02.mkv", "extras/NCOP.mkv"} {
		p := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		b := bytes.Repeat([]byte{byte('a' + i)}, 300<<10+i*1000) // pieces span files
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		payloads[name] = b
	}
	file, hash := torrentOf(t, folder)
	so := testOptions(t)
	storeTorrent(t, so, file, src, false)
	seed := open(t, so)
	waitFor(t, seed, hash, "the seeder's check", func(tr client.Torrent) bool { return tr.Progress == 1 })

	save := t.TempDir()
	leech := open(t, testOptions(t))
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	for name, want := range payloads {
		got, err := os.ReadFile(filepath.Join(save, "Show - Batch", filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s differs (err %v)", name, err)
		}
	}
	if err := leech.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(save, "Show - Batch")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder is still there after Remove with deleteFiles: %v", err)
	}
}

func TestStoppedAddThenResume(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, _ := seeder(t, "episode-02.mkv", 1<<20)
	save := t.TempDir()
	leech := open(t, testOptions(t))
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save, Paused: true}); err != nil {
		t.Fatal(err)
	}
	if err := leech.AddPeer(hash, seed.Addr()); err != nil {
		t.Fatal(err)
	}
	// Waits for a transfer that must not happen: a running torrent has the whole MiB over
	// loopback within a few milliseconds.
	time.Sleep(200 * time.Millisecond)
	tr, _ := get(t, leech, hash)
	if !tr.Stopped || tr.Downloaded != 0 || tr.Progress != 0 || tr.State != client.StateQueued {
		t.Fatalf("a Paused add transferred or is not listed stopped: %+v", tr)
	}
	if entries, _ := os.ReadDir(save); len(entries) != 0 {
		t.Errorf("a stopped torrent wrote %d files", len(entries))
	}
	if err := leech.Resume(hash); err != nil {
		t.Fatal(err)
	}
	waitFor(t, leech, hash, "completion after Resume", func(tr client.Torrent) bool { return tr.State == client.StateCompleted && !tr.Stopped })
}

func TestWrongInfoHashIsRefused(t *testing.T) {
	file, _, _ := makeTorrent(t, t.TempDir(), "x.mkv", 1024)
	e := open(t, testOptions(t))
	err := e.Add(context.Background(), client.AddRequest{TorrentFile: file,
		InfoHash: "0000000000000000000000000000000000000000", SavePath: t.TempDir()})
	if err == nil {
		t.Fatal("a .torrent with another info hash than the release's was accepted")
	}
	if ts, _ := e.List(context.Background(), ""); len(ts) != 0 {
		t.Errorf("the refused torrent is listed: %+v", ts)
	}
}

// TestResumeAfterRestart closes the downloading engine halfway and opens a new one on the same
// folder and database: it adds the torrent again and continues from the pieces it has.
func TestResumeAfterRestart(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, payload := seeder(t, "episode-03.mkv", 3<<20)
	o := testOptions(t)
	o.DownloadLimit = 1 << 20 // half the data (1.5 MiB) after the 1 MiB burst and half a second
	save := t.TempDir()
	leech, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save, Tags: []string{"mimamori"}}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "half the data", func(tr client.Torrent) bool { return tr.Progress >= 0.5 })
	if err := leech.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(o.Dir, cleanMarker)); err != nil {
		t.Fatalf("no clean-shutdown marker after Close: %v", err)
	}
	rows, _ := o.Store.ListEmbeddedTorrents(ctx, "embedded")
	if len(rows) != 1 || rows[0].Downloaded == 0 {
		t.Fatalf("stored after Close: %+v", rows)
	}
	before := rows[0].Downloaded

	o.DownloadLimit = 0
	again := open(t, o)
	tr := waitFor(t, again, hash, "the restored torrent's pieces", func(tr client.Torrent) bool { return tr.Progress > 0 })
	if tr.SavePath != save || len(tr.Tags) != 1 || tr.Name != "episode-03.mkv" {
		t.Errorf("the restored torrent lost its fields: %+v", tr)
	}
	_ = again.AddPeer(hash, seed.Addr())
	done := waitFor(t, again, hash, "completion after the restart", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if fresh := done.Downloaded - before; fresh >= int64(len(payload)) {
		t.Errorf("downloaded %d bytes after the restart, want less than the whole %d", fresh, len(payload))
	}
	got, _ := os.ReadFile(filepath.Join(save, "episode-03.mkv"))
	if !bytes.Equal(got, payload) {
		t.Fatal("the resumed download differs from the seeder's file")
	}
}

// TestCrashVerifiesData corrupts a finished download while the engine is down and removes the
// clean-shutdown marker (what a crash leaves): the next start verifies, finds the bad piece and
// downloads it again.
func TestCrashVerifiesData(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, payload := seeder(t, "episode-04.mkv", 2<<20)
	o := testOptions(t)
	save := t.TempDir()
	leech, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	if err := leech.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(save, "episode-04.mkv")
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("garbage"), pieceLength+10); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.Remove(filepath.Join(o.Dir, cleanMarker)); err != nil {
		t.Fatal(err)
	}

	again := open(t, o)
	tr := waitFor(t, again, hash, "the verification", func(tr client.Torrent) bool { return tr.ClientState != "checking" })
	if tr.Progress >= 1 {
		t.Fatalf("after the crash the corrupt download is still listed complete: %+v", tr)
	}
	_ = again.AddPeer(hash, seed.Addr())
	waitFor(t, again, hash, "repair", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, payload) {
		t.Fatal("the repaired file differs from the seeder's")
	}
}

// A file of a finished torrent that is deleted by hand makes its pieces incomplete again.
func TestDeletedFileIsNotComplete(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file, hash, _ := makeTorrent(t, dir, "episode-09.mkv", 1<<20)
	o := testOptions(t)
	storeTorrent(t, o, file, dir, true)
	e := open(t, o)
	waitFor(t, e, hash, "the check", func(tr client.Torrent) bool { return tr.Progress == 1 })
	if err := e.Remove(ctx, hash, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "episode-09.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: dir, Paused: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if tr, _ := get(t, e, hash); tr.Progress != 0 {
		t.Fatalf("the piece database claims a deleted file: %+v", tr)
	}
}

func TestMagnetGetsMetadataAndKeepsIt(t *testing.T) {
	ctx := context.Background()
	seed, _, hash, payload := seeder(t, "episode-05.mkv", 1<<20)
	o := testOptions(t)
	save := t.TempDir() // before the engine: cleanups run last in, first out
	leech := open(t, o)
	if err := leech.Add(ctx, client.AddRequest{Magnet: "magnet:?xt=urn:btih:" + hash + "&dn=x", InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	if tr, _ := get(t, leech, hash); tr.State != client.StateQueued || tr.ClientState != "metadata" {
		t.Errorf("before the metadata: %+v", tr)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	got, _ := os.ReadFile(filepath.Join(save, "episode-05.mkv"))
	if !bytes.Equal(got, payload) {
		t.Fatal("file differs")
	}
	eventually(t, "the metadata in the database", func() bool {
		rows, _ := o.Store.ListEmbeddedTorrents(ctx, "embedded")
		return len(rows) == 1 && len(rows[0].Torrent) > 0 && rows[0].Name == "episode-05.mkv"
	})
}

func TestCancelledContext(t *testing.T) {
	e := open(t, testOptions(t))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.List(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("List with a cancelled context: %v", err)
	}
}

// A second engine on the same folder (a CLI command while the service runs) fails at once.
func TestSecondEngineIsRefused(t *testing.T) {
	o := testOptions(t)
	open(t, o)
	if _, err := Open(o); !errors.Is(err, ErrInUse) {
		t.Fatalf("a second engine on the same folder: %v, want ErrInUse", err)
	}
}

func TestDeeplyNestedTorrentIsRefused(t *testing.T) {
	e := open(t, testOptions(t))
	deep := []byte("d4:info" + strings.Repeat("l", 5_000_000) + "e")
	if err := e.Add(context.Background(), client.AddRequest{TorrentFile: deep, SavePath: t.TempDir()}); err == nil {
		t.Fatal("a deeply nested .torrent was accepted")
	}
}
