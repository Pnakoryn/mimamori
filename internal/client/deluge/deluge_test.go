// SPDX-License-Identifier: GPL-3.0-or-later

package deluge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/clienttest"
	"github.com/Pnakoryn/mimamori/internal/provider"
)

func addReq(name string, tags ...string) (client.AddRequest, string) {
	file, hash := clienttest.TestTorrent(name)
	return client.AddRequest{TorrentFile: file, InfoHash: hash, SavePath: "/mnt/anime/Show", Tags: tags}, hash
}

func TestLoginConnectsToTheDaemon(t *testing.T) {
	f := newFake()
	f.hosts = [][]any{{"h1", "10.0.0.5", 58846, "Online"}, {"h2", "10.0.0.6", 58846, "Online"}}
	c := newClient(t, f)
	c.daemon = "10.0.0.6:58846"
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.connects) != 1 || f.connects[0] != "h2" {
		t.Errorf("connected to %v, want h2", f.connects)
	}
	if err := c.Check(context.Background()); err != nil || f.logins != 1 {
		t.Errorf("second check: %v, %d logins; want the session reused", err, f.logins)
	}

	c2 := newClient(t, newFake())
	c2.daemon = "nowhere"
	if err := c2.Check(context.Background()); err == nil {
		t.Error("an unknown daemon was accepted")
	}
}

func TestAlreadyConnectedSkipsConnect(t *testing.T) {
	f := newFake()
	f.connected = true
	if err := newClient(t, f).Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.connects) != 0 {
		t.Errorf("web.connect called: %v", f.connects)
	}
}

func TestRelogin(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.List(ctx, ""); err != nil {
		t.Fatal(err)
	}
	f.expire()
	if _, err := c.List(ctx, ""); err != nil {
		t.Fatalf("after the session expired: %v", err)
	}
	if f.logins != 2 {
		t.Errorf("%d logins, want 2", f.logins)
	}
}

// Concurrent requests that all find the session expired share one login.
func TestConcurrentRequestsShareOneLogin(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.List(ctx, ""); err != nil {
		t.Fatal(err)
	}
	f.expire()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = c.List(ctx, "")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Errorf("%d logins for the expired session, want one new one (2 in all)", f.logins)
	}
}

func TestWrongPassword(t *testing.T) {
	c := newClient(t, newFake(), "wrong")
	if _, err := c.List(context.Background(), ""); !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("got %v, want ErrUnauthorized", err)
	}
}

func TestNotConfigured(t *testing.T) {
	c, _ := New(Options{})
	if _, err := c.List(context.Background(), ""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
}

func TestAddSetsLabelAndMapsPaths(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	req, hash := addReq("a.bin", client.Tag, client.SeriesTag(42))
	if err := c.Add(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	tr := f.torrents[hash]
	if tr == nil || tr.label != "mimamori-42" || tr.location != "/downloads/anime/Show" {
		t.Fatalf("stored %+v", tr)
	}
	for _, tag := range []string{client.Tag, "mimamori-42", ""} {
		ts, err := c.List(context.Background(), tag)
		if err != nil || len(ts) != 1 || ts[0].SavePath != "/mnt/anime/Show" {
			t.Fatalf("List(%q) = %+v, %v", tag, ts, err)
		}
		if !slices.Equal(ts[0].Tags, []string{client.Tag, "mimamori-42"}) {
			t.Errorf("tags %v", ts[0].Tags)
		}
	}
	if ts, _ := c.List(context.Background(), "mimamori-7"); len(ts) != 0 {
		t.Errorf("listed under another series: %+v", ts)
	}
}

func TestMagnetAdd(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	_, hash := clienttest.TestTorrent("m.bin")
	err := c.Add(context.Background(), client.AddRequest{Magnet: clienttest.Magnet(hash, "m"), InfoHash: hash,
		SavePath: "/mnt/anime/X", Tags: []string{client.Tag}})
	if err != nil || f.torrents[hash] == nil || f.torrents[hash].label != client.Tag {
		t.Fatalf("%v, %+v", err, f.torrents[hash])
	}
}

func TestAddDuplicateAndWrongHash(t *testing.T) {
	c := newClient(t, newFake())
	req, _ := addReq("d.bin", client.Tag)
	if err := c.Add(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Add(context.Background(), req); err == nil {
		t.Error("a second add of the same torrent succeeded")
	}
	req.InfoHash = "0123456789012345678901234567890123456789"
	if err := c.Add(context.Background(), req); err == nil {
		t.Error("a torrent of another release was added")
	}
}

func TestAddRemovesTheTorrentWhenLabellingFails(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	ctx := context.Background()
	req, hash := addReq("l.bin", client.Tag)
	f.failSetLabel = true
	if err := c.Add(ctx, req); err == nil {
		t.Fatal("Add succeeded although label.set_torrent failed")
	}
	if f.torrents[hash] != nil || !slices.Equal(f.removes, []bool{false}) {
		t.Fatalf("torrent %+v, removes %v; want it removed without its data", f.torrents[hash], f.removes)
	}
	f.failSetLabel = false
	if err := c.Add(ctx, req); err != nil || f.torrents[hash] == nil || f.torrents[hash].label != client.Tag {
		t.Fatalf("second add: %v, %+v", err, f.torrents[hash])
	}
}

func TestMissingLabelPlugin(t *testing.T) {
	f := newFake()
	f.plugins = nil
	c := newClient(t, f)
	req, _ := addReq("p.bin", client.Tag)
	if err := c.Add(context.Background(), req); !errors.Is(err, ErrNoLabelPlugin) {
		t.Fatalf("Add: %v", err)
	}
	if len(f.torrents) != 0 {
		t.Errorf("torrent added without a label: %v", f.torrents)
	}
	if _, err := c.List(context.Background(), client.Tag); !errors.Is(err, ErrNoLabelPlugin) {
		t.Errorf("List by tag: %v", err)
	}
	if _, err := c.List(context.Background(), ""); err != nil {
		t.Errorf("List of all: %v", err)
	}
	if err := c.Check(context.Background()); !errors.Is(err, ErrNoLabelPlugin) {
		t.Errorf("Check: %v", err)
	}
	// Without tags or category nothing needs the plugin.
	req.Tags = nil
	if err := c.Add(context.Background(), req); err != nil {
		t.Errorf("unlabelled add: %v", err)
	}
}

func TestPausedAdd(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	req, hash := addReq("s.bin", client.Tag)
	req.Paused = true
	if err := c.Add(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if f.torrents[hash].state != "Paused" || f.count("core.pause_torrents") != 0 {
		t.Errorf("state %s, %d pauses", f.torrents[hash].state, f.count("core.pause_torrents"))
	}
}

func TestPausedAddThatCannotBeStopped(t *testing.T) {
	f := newFake()
	f.ignorePause = true
	c := newClient(t, f)
	req, hash := addReq("n.bin", client.Tag)
	req.Paused = true
	err := c.Add(context.Background(), req)
	if !errors.Is(err, client.ErrNotStopped) {
		t.Fatalf("got %v, want ErrNotStopped", err)
	}
	if f.torrents[hash] == nil {
		t.Error("the torrent is expected to stay listed for the caller to remove")
	}
	if f.count("core.pause_torrents") != 1 {
		t.Errorf("%d pause requests, want 1", f.count("core.pause_torrents"))
	}
}

func TestRecheck(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	req, hash := addReq("r.bin", client.Tag)
	if err := c.Add(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := c.Recheck(context.Background(), hash); err != nil || f.torrents[hash].state != "Checking" {
		t.Fatalf("%v, %s", err, f.torrents[hash].state)
	}
}

func TestMapState(t *testing.T) {
	for _, tc := range []struct {
		state string
		prog  float64
		want  client.State
	}{
		{"Downloading", 10, client.StateDownloading}, {"Seeding", 100, client.StateCompleted},
		{"Paused", 100, client.StateCompleted}, {"Paused", 10, client.StateQueued},
		{"Queued", 0, client.StateQueued}, {"Checking", 50, client.StateQueued},
		{"Error", 100, client.StateFailed}, {"Moving", 100, client.StateDownloading},
		{"Moving", 40, client.StateDownloading},
	} {
		if got := mapState(tc.state, tc.prog); got != tc.want {
			t.Errorf("mapState(%s, %v) = %s, want %s", tc.state, tc.prog, got, tc.want)
		}
	}
}
