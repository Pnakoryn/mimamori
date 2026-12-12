// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestMaxActiveQueues(t *testing.T) {
	ctx := context.Background()
	o := testOptions(t)
	o.MaxActive = 1
	e := open(t, o)
	src := t.TempDir()
	var hashes []string
	for _, name := range []string{"a.mkv", "b.mkv"} {
		file, hash, _ := makeTorrent(t, src, name, 64<<10)
		if err := e.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, hash)
		time.Sleep(10 * time.Millisecond) // a later added_at
	}
	first, _ := get(t, e, hashes[0])
	second, _ := get(t, e, hashes[1])
	if first.ClientState == "queued" || second.ClientState != "queued" || second.State != client.StateQueued {
		t.Fatalf("with max_active 1: %s / %s", first.ClientState, second.ClientState)
	}
	if err := e.Remove(ctx, hashes[0], true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, e, hashes[1], "the queued torrent to start", func(tr client.Torrent) bool { return tr.ClientState != "queued" })
}

// seedThenFinish downloads a torrent with the seeding rules set and returns the leecher.
func seedThenFinish(t *testing.T, action string, finished func(context.Context, string, string) (bool, bool)) (*Engine, string, string) {
	t.Helper()
	ctx := context.Background()
	seed, file, hash, payload := seeder(t, "episode-06.mkv", 1<<20)
	o := testOptions(t)
	// The seeding rules must not remove the torrent before the test has looked at it: the
	// dispatcher is "not done" until the checks below ran, however long a loaded machine takes.
	var checked atomic.Bool
	o.SeedTime, o.SeedAction = 50*time.Millisecond, action
	o.Finished = func(ctx context.Context, hash, dir string) (bool, bool) {
		if !checked.Load() {
			return false, false
		}
		return finished(ctx, hash, dir)
	}
	save := t.TempDir()
	leech := open(t, o)
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.Progress == 1 })
	got, _ := os.ReadFile(filepath.Join(save, "episode-06.mkv"))
	if !bytes.Equal(got, payload) {
		t.Fatal("file differs")
	}
	checked.Store(true)
	return leech, hash, filepath.Join(save, "episode-06.mkv")
}

func TestSeedingStopWaitsForTheDispatcher(t *testing.T) {
	var done atomic.Bool
	var asked atomic.Int32
	leech, hash, _ := seedThenFinish(t, SeedStop, func(context.Context, string, string) (bool, bool) {
		asked.Add(1)
		return done.Load(), false
	})
	eventually(t, "the rules to ask the dispatcher", func() bool { return asked.Load() > 0 })
	if tr, _ := get(t, leech, hash); tr.Stopped || tr.State != client.StateCompleted {
		t.Fatalf("stopped before the dispatcher was done: %+v", tr)
	}
	done.Store(true)
	tr := waitFor(t, leech, hash, "the seeding to stop", func(tr client.Torrent) bool { return tr.Stopped })
	if tr.State != client.StateCompleted || tr.ClientState != "complete" {
		t.Errorf("after seeding: %+v", tr)
	}
	rows, _ := leech.opts.Store.ListEmbeddedTorrents(context.Background(), "embedded")
	if len(rows) != 1 || !rows[0].Seeded || rows[0].CompletedAt == nil {
		t.Errorf("stored: %+v", rows)
	}
}

func TestSeedingRemoveKeepsLibraryFiles(t *testing.T) {
	leech, hash, file := seedThenFinish(t, SeedRemove, func(context.Context, string, string) (bool, bool) { return true, false })
	eventually(t, "the removal", func() bool { _, ok := get(t, leech, hash); return !ok })
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the files were not copies, but they are gone: %v", err)
	}
}

func TestSeedingRemoveDeletesCopiedFiles(t *testing.T) {
	leech, hash, file := seedThenFinish(t, SeedRemove, func(context.Context, string, string) (bool, bool) { return true, true })
	eventually(t, "the removal", func() bool { _, ok := get(t, leech, hash); return !ok })
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy in download_dir is still there: %v", err)
	}
}

func TestFinishedFromTheDownloadsTable(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	f := finishedFrom(st)
	hash := "0123456789abcdef0123456789abcdef01234567"
	if done, copied := f(ctx, hash, "/dl"); !done || copied {
		t.Errorf("unknown to the dispatcher: %v %v", done, copied)
	}
	put := func(state store.DownloadState, path string) {
		if err := st.UpsertDownload(ctx, store.Download{InfoHash: hash, ClientID: hash, SavePath: path, State: state}); err != nil {
			t.Fatal(err)
		}
	}
	put(store.DownloadDownloading, "/dl")
	if done, _ := f(ctx, hash, "/dl"); done {
		t.Error("an active download counts as finished")
	}
	put(store.DownloadCompleted, "/dl")
	if done, copied := f(ctx, hash, "/dl"); !done || copied {
		t.Errorf("completed in place: %v %v", done, copied)
	}
	put(store.DownloadCompleted, "/library/Show")
	if done, copied := f(ctx, hash, "/dl"); !done || !copied {
		t.Errorf("completed and copied: %v %v", done, copied)
	}
	for _, state := range []store.DownloadState{store.DownloadFailed, store.DownloadRemoved} {
		put(state, "/dl")
		if done, copied := f(ctx, hash, "/dl"); !done || copied {
			t.Errorf("%s is no longer active, so finished and not copied: %v %v", state, done, copied)
		}
	}
}

// TestProxyCarriesEverySocket is the hard requirement: with a proxy set, the engine
// opens no connection of its own. The peer it is given is a trap listener that the proxy sends
// on to the seeder; a direct dial would land in the trap.
func TestProxyCarriesEverySocket(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, payload := seeder(t, "episode-07.mkv", 1<<20)
	trap, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = trap.Close() }()
	var direct atomic.Int32
	go func() {
		for {
			c, err := trap.Accept()
			if err != nil {
				return
			}
			direct.Add(1)
			_ = c.Close()
		}
	}()
	px := startSOCKS5(t, &socks5{user: "me", pwd: "pw", rewrite: map[string]string{trap.Addr().String(): seed.Addr()}})
	o := testOptions(t)
	o.Proxy = &Proxy{Addr: px.addr, Username: "me", Password: func(context.Context) (string, error) { return "pw", nil }}
	o.DHT, o.UTP, o.UPnP = true, true, true // all three must be forced off
	save := t.TempDir()
	leech := open(t, o)
	for _, l := range leech.cl.Listeners() {
		t.Errorf("the engine listens on %s %s in proxy mode", l.Addr().Network(), l.Addr())
	}
	if n := len(leech.cl.DhtServers()); n != 0 {
		t.Errorf("%d DHT servers in proxy mode", n)
	}
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, trap.Addr().String())
	waitFor(t, leech, hash, "completion through the proxy", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	got, _ := os.ReadFile(filepath.Join(save, "episode-07.mkv"))
	if !bytes.Equal(got, payload) {
		t.Fatal("file differs")
	}
	if n := direct.Load(); n != 0 {
		t.Errorf("%d connections went around the proxy", n)
	}
	if seen := px.targets(); len(seen) == 0 || seen[0] != trap.Addr().String() {
		t.Errorf("the proxy saw %v", seen)
	}
}

// With bind_address, peer connections come from that address.
func TestBindAddressDials(t *testing.T) {
	ctx := context.Background()
	seed, file, hash, _ := seeder(t, "episode-08.mkv", 256<<10)
	o := testOptions(t)
	o.ListenHost, o.BindAddress = "", "127.0.0.1"
	save := t.TempDir() // before the engine: cleanups run last in, first out
	leech := open(t, o)
	if leech.net.mode != modeBind {
		t.Fatalf("mode %s", leech.net.mode)
	}
	if err := leech.Add(ctx, client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	_ = leech.AddPeer(hash, seed.Addr())
	waitFor(t, leech, hash, "completion", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	for _, a := range leech.Addrs() {
		if !bytes.Contains([]byte(a), []byte("127.0.0.1:")) {
			t.Errorf("listens on %s, want only 127.0.0.1", a)
		}
	}
}

// The seeding time counts from the first completion: a restart does not reset it.
func TestCompletionSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file, hash, _ := makeTorrent(t, dir, "episode-10.mkv", 512<<10)
	o := testOptions(t)
	start := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	o.Now = func() time.Time { return start }
	storeTorrent(t, o, file, dir, false)
	e, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	var first time.Time
	eventually(t, "the completion to be stored", func() bool {
		rows, _ := o.Store.ListEmbeddedTorrents(ctx, "embedded")
		if len(rows) == 1 && rows[0].CompletedAt != nil {
			first = *rows[0].CompletedAt
			return true
		}
		return false
	})
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	o.Now = func() time.Time { return start.Add(time.Hour) } // the restart is an hour later
	again := open(t, o)
	waitFor(t, again, hash, "the restored torrent", func(tr client.Torrent) bool { return tr.State == client.StateCompleted })
	time.Sleep(10 * o.Tick)
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
	rows, _ := o.Store.ListEmbeddedTorrents(ctx, "embedded")
	if len(rows) != 1 || rows[0].CompletedAt == nil || !rows[0].CompletedAt.Equal(first) {
		t.Errorf("completed at %v before the restart, now %+v", first, rows)
	}
}
