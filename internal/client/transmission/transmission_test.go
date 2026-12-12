// SPDX-License-Identifier: GPL-3.0-or-later

package transmission

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/clienttest"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/provider/providertest"
)

var testMap = client.NewPathMap(config.PathMappings{{Local: "/mnt/anime", Remote: "/downloads/anime"}})

func serve(t *testing.T, f *fake) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv
}

func newClient(t *testing.T, f *fake) *Client {
	t.Helper()
	srv := serve(t, f)
	c, err := New(Options{URL: srv.URL, Username: "admin", Category: "anime", PathMap: testMap,
		Password: func(context.Context) (string, error) { return "secret", nil }})
	if err != nil {
		t.Fatal(err)
	}
	c.stopWait, c.stopPoll = 300*time.Millisecond, 5*time.Millisecond
	return c
}

func contractFake(sc clienttest.Scenario) *fake {
	f := newFake()
	f.badPass = sc == clienttest.BadCredentials
	return f
}

func TestContract(t *testing.T) {
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"},
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			return newClient(t, contractFake(sc))
		}})
}

// The adapter's client, built by the registry and reading the password through the secret
// resolver, passes the suite too.
func TestContractAdapter(t *testing.T) {
	var log providertest.Log
	clienttest.Run(t, clienttest.Harness{SaveRoot: "/mnt/anime", Secrets: []string{"secret"}, Log: &log,
		New: func(t *testing.T, sc clienttest.Scenario) client.DownloadClient {
			srv := serve(t, contractFake(sc))
			deps := provider.Deps{Log: log.Logger(), Secrets: func(_ context.Context, name string) (string, error) {
				if name != "client.transmission.password" {
					t.Errorf("asked for secret %q", name)
				}
				return "secret", nil
			}}
			return providertest.CheckAdapter(t, client.APIVersion, Adapter(), provider.Instance{
				Settings: map[string]any{"url": srv.URL, "username": "admin", "category": "anime",
					"password_file": "/etc/mimamori/transmission.pass", // the core's, skipped by the adapter
					"path_map":      []map[string]any{{"local": "/mnt/anime", "remote": "/downloads/anime"}}},
			}, deps)
		}})
}

func TestSessionHandshakeShared(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = c.List(context.Background(), "")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if n := f.sessions.Load(); n < 1 || n > 8 {
		t.Errorf("%d handshakes", n)
	}
	before := f.sessions.Load()
	for range 3 {
		if _, err := c.List(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if f.sessions.Load() != before {
		t.Error("requests after the handshake started another one")
	}
}

func TestSessionRotation(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	if _, err := c.List(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	f.rotate("sid-2")
	if _, err := c.List(context.Background(), ""); err != nil {
		t.Fatalf("after the daemon changed the session id: %v", err)
	}
}

func TestPathMapAndLabels(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	file, hash := clienttest.TestTorrent("a.bin")
	err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, SavePath: "/mnt/anime/Show",
		Tags: []string{"mimamori", "mimamori-7"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.torrents[hash].Dir; got != "/downloads/anime/Show" {
		t.Errorf("download-dir = %q", got)
	}
	if got := f.torrents[hash].Labels; !slices.Equal(got, []string{"category:anime", "mimamori", "mimamori-7"}) {
		t.Errorf("labels = %v (the default category should be applied)", got)
	}
	ts, err := c.List(context.Background(), "mimamori-7")
	if err != nil || len(ts) != 1 {
		t.Fatalf("List = %v, %v", ts, err)
	}
	if ts[0].SavePath != "/mnt/anime/Show" || ts[0].Category != "anime" || !slices.Equal(ts[0].Tags, []string{"mimamori", "mimamori-7"}) {
		t.Errorf("listed %+v", ts[0])
	}
	if c.RemotePath("/mnt/anime/Show") != "/downloads/anime/Show" {
		t.Error("RemotePath")
	}
}

func TestStoppedAddWrongHash(t *testing.T) {
	f := newFake()
	c := newClient(t, f)
	file, hash := clienttest.TestTorrent("a.bin")
	err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, InfoHash: strings.Repeat("0", 40), Paused: true})
	if err == nil || !strings.Contains(err.Error(), hash) {
		t.Fatalf("err = %v, want a hash mismatch naming %s", err, hash)
	}
	if len(f.torrents) != 0 {
		t.Error("the wrong torrent was left in the client")
	}
}

// A duplicate answer (the link is a torrent the client already has) is an error for both add
// modes, and the existing torrent is left alone: no removal, no change.
func TestAddDuplicateKeepsExistingTorrent(t *testing.T) {
	for _, paused := range []bool{true, false} {
		t.Run(fmt.Sprintf("paused=%v", paused), func(t *testing.T) {
			f := newFake()
			c := newClient(t, f)
			file, hash := clienttest.TestTorrent("a.bin")
			f.torrents[hash] = &fakeTorrent{Hash: hash, Name: "mine", Status: statusDownloading, Labels: []string{"mine"}}
			f.order = append(f.order, hash)
			// The indexer advertised another hash than the link's torrent.
			req := client.AddRequest{TorrentFile: file, InfoHash: strings.Repeat("0", 40), Paused: paused, Tags: []string{"mimamori"}}
			err := c.Add(context.Background(), req)
			if err == nil || !strings.Contains(err.Error(), "already in the client") {
				t.Fatalf("err = %v, want already in the client", err)
			}
			if f.removed.Load() != 0 {
				t.Error("torrent-remove was sent")
			}
			tr := f.torrents[hash]
			if tr == nil || tr.Status != statusDownloading || !slices.Equal(tr.Labels, []string{"mine"}) {
				t.Errorf("the existing torrent changed: %+v", tr)
			}
		})
	}
}

func TestStoppedAddStopsRunningTorrent(t *testing.T) {
	f := newFake()
	f.ignorePaused = true
	f.stubborn.Store(2)
	c := newClient(t, f)
	file, hash := clienttest.TestTorrent("a.bin")
	if err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, InfoHash: hash, Paused: true}); err != nil {
		t.Fatal(err)
	}
	if f.torrents[hash].Status != statusStopped {
		t.Error("not stopped")
	}
}

func TestStoppedAddNeverStops(t *testing.T) {
	f := newFake()
	f.ignorePaused = true
	f.stubborn.Store(1 << 20)
	c := newClient(t, f)
	file, hash := clienttest.TestTorrent("a.bin")
	err := c.Add(context.Background(), client.AddRequest{TorrentFile: file, InfoHash: hash, Paused: true})
	if !errors.Is(err, client.ErrNotStopped) {
		t.Fatalf("err = %v, want ErrNotStopped", err)
	}
}

func TestStates(t *testing.T) {
	for _, tc := range []struct {
		in   torrentInfo
		want client.State
	}{
		{torrentInfo{Status: statusDownloading, Percent: 0.5}, client.StateDownloading},
		{torrentInfo{Status: statusDownloading, Percent: 0.5, Stalled: true}, client.StateStalled},
		{torrentInfo{Status: statusDownloadWait}, client.StateQueued},
		{torrentInfo{Status: statusChecking}, client.StateQueued},
		{torrentInfo{Status: statusStopped, Percent: 0.2}, client.StateQueued},
		{torrentInfo{Status: statusSeeding, Percent: 1}, client.StateCompleted},
		{torrentInfo{Status: statusStopped, Percent: 1}, client.StateCompleted},
		{torrentInfo{Status: statusDownloading, Error: 3}, client.StateFailed},
		{torrentInfo{Status: statusDownloading, Error: 2}, client.StateDownloading}, // tracker error
	} {
		if got := tc.in.state(); got != tc.want {
			t.Errorf("%+v: state = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestBadPasswordIsUnauthorized(t *testing.T) {
	f := newFake()
	f.pass = "other"
	err := newClient(t, f).Check(context.Background())
	if !errors.Is(err, provider.ErrUnauthorized) || strings.Contains(fmt.Sprint(err), "secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckAndUnconfigured(t *testing.T) {
	c := newClient(t, newFake())
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v", err)
	}
	built, err := Adapter().New(provider.Instance{Settings: map[string]any{}}, provider.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := built.List(context.Background(), ""); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("List without url: %v", err)
	}
}

func TestURLForms(t *testing.T) {
	for in, want := range map[string]string{
		"http://h:9091":                     "http://h:9091/transmission/rpc",
		"http://h:9091/":                    "http://h:9091/transmission/rpc",
		"http://h:9091/transmission/rpc":    "http://h:9091/transmission/rpc",
		"https://h/proxy/transmission/rpc/": "https://h/proxy/transmission/rpc",
		"http://user:pw@h:9091/":            "http://user:pw@h:9091/transmission/rpc",
	} {
		c, err := New(Options{URL: in})
		if err != nil || c.endpoint != want {
			t.Errorf("%s: %v, %v", in, c, err)
		}
	}
	c, _ := New(Options{URL: "http://user:pw@h:9091"})
	if strings.Contains(fmt.Sprintf("%v %#v", c, c), "pw") {
		t.Error("the formatted client shows the URL password")
	}
}
