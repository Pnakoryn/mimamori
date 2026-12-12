// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// Every engine in these tests listens on 127.0.0.1 only, without DHT, PEX, UPnP or
// trackers; peers are introduced with AddPeer. The torrents are made here from random data.
// Nothing leaves the machine.

const pieceLength = 256 << 10

func newStore(t testing.TB) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// testOptions are loopback-only options with a fresh store and folder.
func testOptions(t testing.TB) Options {
	t.Helper()
	// StallAfter is short: a loopback transfer that stops (a starved runner can lose a peer's
	// request) is reconnected after 2 s of silence, not after the minute of production.
	return Options{Instance: "embedded", Dir: t.TempDir(), Store: newStore(t), ListenHost: "127.0.0.1",
		Encryption: EncryptionPrefer, SeedAction: SeedStop, Tick: 20 * time.Millisecond,
		StallAfter: 2 * time.Second}
}

func open(t testing.TB, o Options) *Engine {
	t.Helper()
	e, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// makeTorrent writes size random bytes to dir/name and returns a tracker-less .torrent for it.
func makeTorrent(t testing.TB, dir, name string, size int) (file []byte, hash string, payload []byte) {
	t.Helper()
	payload = make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	file, hash = torrentOf(t, p)
	return file, hash, payload
}

// torrentOf builds a .torrent of a file or folder.
func torrentOf(t testing.TB, p string) ([]byte, string) {
	t.Helper()
	info := metainfo.Info{PieceLength: pieceLength}
	if err := info.BuildFromFilePath(p); err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{CreatedBy: "mimamori test"}
	var err error
	if mi.InfoBytes, err = bencode.Marshal(info); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mi.HashInfoBytes().HexString()
}

// seeder returns an engine seeding a new torrent of size bytes.
func seeder(t testing.TB, name string, size int) (e *Engine, file []byte, hash string, payload []byte) {
	t.Helper()
	dir := t.TempDir()
	file, hash, payload = makeTorrent(t, dir, name, size)
	o := testOptions(t)
	o.Ratio = 0 // seed for ever
	storeTorrent(t, o, file, dir, false)
	e = open(t, o)
	waitFor(t, e, hash, "the seeder to verify its data", func(tr client.Torrent) bool { return tr.Progress == 1 })
	return e, file, hash, payload
}

// storeTorrent records a torrent whose data is already in dir, as a previous run of the
// engine would have: Add refuses a torrent whose files exist, so a seeder's torrent comes in
// through restore, which verifies it (there is no clean-shutdown marker).
func storeTorrent(t testing.TB, o Options, file []byte, dir string, stopped bool) {
	t.Helper()
	mi, err := metainfo.Load(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Store.UpsertEmbeddedTorrent(context.Background(), store.EmbeddedTorrent{Instance: o.Instance,
		InfoHash: mi.HashInfoBytes().HexString(), Torrent: file, SavePath: dir, Stopped: stopped}); err != nil {
		t.Fatal(err)
	}
}

func get(t testing.TB, e *Engine, hash string) (client.Torrent, bool) {
	t.Helper()
	ts, err := e.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range ts {
		if tr.Hash == hash {
			return tr, true
		}
	}
	return client.Torrent{}, false
}

func waitFor(t testing.TB, e *Engine, hash, what string, ok func(client.Torrent) bool) client.Torrent {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		tr, listed := get(t, e, hash)
		if listed && ok(tr) {
			return tr
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %+v (listed %v)", what, tr, listed)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// socks5 is a minimal SOCKS5 server (CONNECT only, optionally with a user name and password)
// on loopback. It records where it was asked to connect and may send a target elsewhere.
type socks5 struct {
	addr      string
	user, pwd string
	rewrite   map[string]string // asked-for target -> where to connect

	mu   sync.Mutex
	seen []string
}

func (s *socks5) targets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

func startSOCKS5(t *testing.T, s *socks5) *socks5 {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s.addr = l.Addr().String()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *socks5) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	buf := make([]byte, 262)
	if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 5 {
		return
	}
	methods := make([]byte, buf[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if s.user != "" {
		if !bytes.Contains(methods, []byte{2}) {
			_, _ = c.Write([]byte{5, 0xff})
			return
		}
		_, _ = c.Write([]byte{5, 2})
		if _, err := io.ReadFull(c, buf[:2]); err != nil {
			return
		}
		user := make([]byte, buf[1])
		_, _ = io.ReadFull(c, user)
		_, _ = io.ReadFull(c, buf[:1])
		pwd := make([]byte, buf[0])
		_, _ = io.ReadFull(c, pwd)
		if string(user) != s.user || string(pwd) != s.pwd {
			_, _ = c.Write([]byte{1, 1})
			return
		}
		_, _ = c.Write([]byte{1, 0})
	} else if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	if _, err := io.ReadFull(c, buf[:4]); err != nil || buf[1] != 1 {
		return
	}
	var host string
	switch buf[3] {
	case 1:
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			return
		}
		host = net.IP(buf[:4]).String()
	case 3:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return
		}
		n := int(buf[0])
		if _, err := io.ReadFull(c, buf[:n]); err != nil {
			return
		}
		host = string(buf[:n])
	default:
		return
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(buf[0])<<8|int(buf[1])))
	s.mu.Lock()
	s.seen = append(s.seen, target)
	s.mu.Unlock()
	if to, ok := s.rewrite[target]; ok {
		target = to
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	up, err := d.DialContext(context.Background(), "tcp", target)
	if err != nil {
		_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer func() { _ = up.Close() }()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	go func() { _, _ = io.Copy(up, c) }()
	_, _ = io.Copy(c, up)
}
