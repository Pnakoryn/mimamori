// SPDX-License-Identifier: GPL-3.0-or-later

// Package embedded is the built-in download client (`[client] type = "embedded"`): a
// BitTorrent engine (github.com/anacrolix/torrent, pinned) inside the service, behind
// client.DownloadClient. docs/adr/0003-embedded-torrent-engine.md has the findings it rests
// on; this package works around what they found:
//
//   - its own plain-file storage (storage.go) instead of the engine's memory-mapped one with
//     part files;
//   - the torrent list in the database (embedded_torrents) and a clean-shutdown marker, with
//     every torrent verified after a crash;
//   - stopped adds stopped by hand right after the add (the engine ignores the add options);
//   - the queue (max_active), the seeding rules and the re-announce of stalled torrents on a
//     one-second ticker (rules.go);
//   - proxy and bind modes that carry every socket (network.go).
package embedded

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/dialer"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/mse"
	"github.com/anacrolix/torrent/storage"
	bolterrors "go.etcd.io/bbolt/errors"
	"golang.org/x/time/rate"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/torrentfile"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Encryption settings (BEP 8 header obfuscation, MSE/PE).
const (
	EncryptionPrefer  = "prefer"  // obfuscated when the peer can, plain otherwise
	EncryptionRequire = "require" // obfuscated (RC4) only; plain peers are refused
	EncryptionOff     = "off"     // plain when the peer can, obfuscated when it insists
)

// Seeding actions: what happens once a finished torrent reached its ratio or seeding time.
const (
	SeedStop   = "stop"   // stop uploading; the torrent stays listed
	SeedRemove = "remove" // remove the torrent (its files in download_dir too, once copied)
)

// Options configure an Engine. The zero value of a field is its default unless noted.
type Options struct {
	// Instance is the [client] instance's name: the key of its rows in the database.
	Instance string
	// Dir keeps the engine's own files: the piece-completion database and the clean-shutdown
	// marker (data_dir/<instance>).
	Dir   string
	Store *store.Store
	Log   *slog.Logger
	// HTTP fetches .torrent links (AddRequest.URL).
	HTTP *http.Client

	// ListenHost and ListenPort are where peers connect to us; ListenHost "" is every
	// interface, and port 0 picks a free one (tests).
	ListenHost string
	ListenPort int
	// UPnP maps the listen port on the router (UPnP IGD; SSDP multicast on the LAN).
	UPnP bool
	// DHT, PEX and UTP switch the DHT, peer exchange and uTP on (the adapter's defaults: on,
	// on, off).
	DHT, PEX, UTP bool
	// Encryption is EncryptionPrefer ("" too), EncryptionRequire or EncryptionOff.
	Encryption string
	// Proxy sends every connection through a SOCKS5 proxy and switches off what cannot go
	// through it: inbound connections, uTP, the DHT, UDP trackers, UPnP and WebRTC.
	Proxy *Proxy
	// BindAddress and BindInterface tie every socket to one address (or the first address of
	// an interface, which on Linux also binds the sockets to the device). UPnP is off then.
	BindAddress, BindInterface string
	// DownloadLimit and UploadLimit are global rates in bytes per second (0: unlimited).
	DownloadLimit, UploadLimit int64
	// MaxActive is how many torrents download at once; the others wait queued (0: no limit).
	MaxActive int
	// Ratio and SeedTime end the seeding of a finished torrent, whichever is reached first
	// (0: no limit of that kind; both 0: seed for ever). SeedAction is SeedStop or SeedRemove.
	Ratio      float64
	SeedTime   time.Duration
	SeedAction string
	// Category is the category of torrents added without one.
	Category string
	// Finished says whether the dispatcher is done with a finished torrent: the download's
	// state in the database is final (completed), and filesCopied when its files were copied
	// out of the torrent's folder into the library (download_dir). The seeding rules wait
	// for it, so that a torrent never vanishes from the list before the tracker saw it
	// complete, and remove the files only when they are copies. Nil: done, not copied.
	Finished func(ctx context.Context, hash, savePath string) (done, filesCopied bool)

	// Tick is the period of the queue and seeding rules (1 s); StallAfter is how long a
	// torrent goes without peers before it is announced again (1 min). Tests shorten them.
	Tick, StallAfter time.Duration
	// Now is the clock (time.Now).
	Now func() time.Time
}

// Engine is a running BitTorrent engine with its torrents.
type Engine struct {
	opts       Options
	net        netPlan
	cl         *torrent.Client
	completion storage.PieceCompletion

	mu       sync.Mutex
	torrents map[string]*entry // by lower-case hex info hash
	closed   bool

	stop chan struct{}
	done chan struct{}
	bg   sync.WaitGroup
}

// entry is a torrent: its row in the database and the engine's handle.
type entry struct {
	row      store.EmbeddedTorrent
	t        *torrent.Torrent
	storage  *fileStorage
	trackers [][]string
	// base* are the transfer totals of earlier sessions; the engine counts from zero.
	baseUp, baseDown int64
	queued           bool               // held back by max_active
	checking         bool               // being verified: after a crash, or over kept files
	verifyMu         sync.Mutex         // held while a piece is verified, and to drop the torrent
	noPeersSince     time.Time          // since when no peer was connected
	idleSince        time.Time          // since when no data arrived (see stallLocked)
	idleDown         int64              // Downloaded when the idle period began
	addedPeers       []torrent.PeerInfo // from AddPeer, offered again when the torrent stalls
	announcedAt      time.Time
	finishedAskedAt  time.Time // the last time the seeding rules asked Options.Finished
	// rates, from the totals one tick ago
	lastUp, lastDown int64
	lastAt           time.Time
	upRate, downRate float64
	savedAt          time.Time
}

// cleanMarker exists while the engine is shut down cleanly. Missing at start means a crash:
// the completion database may claim pieces whose data never reached the disk, so every
// torrent is verified.
const cleanMarker = "clean-shutdown"

// ErrInUse means another process (the running service) has the engine's database open.
var ErrInUse = errors.New("the embedded client's data is in use by another process (is the service running? stop it, or use the web UI)")

var (
	_ client.DownloadClient = (*Engine)(nil)
	_ client.Capable        = (*Engine)(nil)
)

// Open starts an engine and adds the torrents of the previous run again.
//
//nolint:contextcheck // the engine and its restore/verify goroutines live until Close, not for one call
func Open(o Options) (*Engine, error) {
	if o.Store == nil {
		return nil, errors.New("embedded client: no database")
	}
	if o.Dir == "" {
		return nil, errors.New("embedded client: no data directory")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Tick <= 0 {
		o.Tick = time.Second
	}
	if o.StallAfter <= 0 {
		o.StallAfter = time.Minute
	}
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: time.Minute}
	}
	np, err := plan(o)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.Dir, 0o750); err != nil {
		return nil, err
	}
	completion, err := storage.NewBoltPieceCompletion(o.Dir)
	if err != nil {
		if errors.Is(err, bolterrors.ErrTimeout) {
			return nil, ErrInUse
		}
		return nil, fmt.Errorf("embedded client: piece completion: %w", err)
	}
	cl, err := torrent.NewClient(engineConfig(o, np, completion))
	if err != nil {
		_ = completion.Close()
		return nil, fmt.Errorf("embedded client: %w", err)
	}
	if np.dial != nil {
		cl.AddDialer(dialer.WithNetwork{Network: "tcp", Dialer: dialFunc(np.dial)})
	}
	e := &Engine{opts: o, net: np, cl: cl, completion: completion, torrents: map[string]*entry{},
		stop: make(chan struct{}), done: make(chan struct{})}
	if err := e.restore(); err != nil {
		_ = e.closeEngine()
		return nil, err
	}
	go e.loop()
	return e, nil
}

// engineConfig maps the options onto the engine's configuration.
func engineConfig(o Options, np netPlan, completion storage.PieceCompletion) *torrent.ClientConfig {
	cfg := torrent.NewDefaultClientConfig()
	// Each torrent gets a storage rooted at its save path; the default must not open a
	// second completion database.
	cfg.DefaultStorage = newFileStorage(o.Dir, completion, true)
	cfg.DataDir = o.Dir
	cfg.Slogger = slog.New(levelAtLeast{o.Log.With("component", "embedded").Handler(), slog.LevelWarn})
	cfg.ListenPort = o.ListenPort
	host := np.listenHost
	cfg.ListenHost = func(string) string { return host }
	if ip := net.ParseIP(host); ip != nil {
		// One address means one address family; the other one could not listen on it.
		cfg.DisableIPv6 = ip.To4() != nil
		cfg.DisableIPv4 = ip.To4() == nil
	}
	cfg.Seed = true // the seeding rules stop each torrent's upload themselves
	cfg.NoDHT = !o.DHT
	cfg.DisablePEX = !o.PEX
	cfg.DisableUTP = !o.UTP
	cfg.NoDefaultPortForwarding = !o.UPnP
	cfg.DisableWebtorrent = true // WebRTC peers: browsers only, and a large attack surface
	switch o.Encryption {
	case EncryptionRequire:
		cfg.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{Preferred: true, RequirePreferred: true}
		cfg.CryptoProvides = mse.CryptoMethodRC4
	case EncryptionOff:
		cfg.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{Preferred: false, RequirePreferred: false}
	default:
		cfg.HeaderObfuscationPolicy = torrent.HeaderObfuscationPolicy{Preferred: true, RequirePreferred: false}
	}
	// The burst must hold the largest single transfer the engine waits for (a 16 KiB chunk,
	// several at once): 256 KiB, or one second's worth when that is more.
	if o.DownloadLimit > 0 {
		cfg.DownloadRateLimiter = rate.NewLimiter(rate.Limit(o.DownloadLimit), int(max(o.DownloadLimit, 256<<10)))
	}
	if o.UploadLimit > 0 {
		cfg.UploadRateLimiter = rate.NewLimiter(rate.Limit(o.UploadLimit), int(max(o.UploadLimit, 256<<10)))
	}
	if np.dial != nil {
		// Our dialer (added after NewClient) carries every peer connection; trackers and web
		// seeds use it too.
		cfg.DialForPeerConns = false
		cfg.TrackerDialContext = np.dial
		cfg.HTTPDialContext = np.dial
		cfg.WebTransport = transport(np.dial)
		cfg.NoDefaultPortForwarding = true
	}
	switch np.mode {
	case modeProxy:
		// Only TCP connections we open can go through SOCKS5 CONNECT. DisableTCP keeps the
		// engine from listening (AcceptPeerConnections alone still opens the port); dialers
		// added with AddDialer are used anyway.
		cfg.AcceptPeerConnections = false
		cfg.DisableTCP = true
		cfg.DisableUTP = true
		cfg.NoDHT = true
		cfg.TrackerListenPacket = func(string, string) (net.PacketConn, error) {
			return nil, errors.New("UDP trackers are off while connections go through a proxy")
		}
	case modeBind:
		cfg.TrackerListenPacket = np.listenPacket
	}
	return cfg
}

type dialFunc DialContext

func (d dialFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d(ctx, network, addr)
}

// levelAtLeast drops records below a level: the engine logs a lot at Info and Debug.
type levelAtLeast struct {
	slog.Handler
	min slog.Level
}

func (h levelAtLeast) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.Handler.Enabled(ctx, l)
}
func (h levelAtLeast) WithAttrs(a []slog.Attr) slog.Handler {
	return levelAtLeast{h.Handler.WithAttrs(a), h.min}
}
func (h levelAtLeast) WithGroup(n string) slog.Handler {
	return levelAtLeast{h.Handler.WithGroup(n), h.min}
}

// restore adds the stored torrents to the engine. After a crash it verifies them, one after
// the other in the background; until then they are listed as queued ("checking").
func (e *Engine) restore() error {
	ctx := context.Background()
	rows, err := e.opts.Store.ListEmbeddedTorrents(ctx, e.opts.Instance)
	if err != nil {
		return err
	}
	marker := filepath.Join(e.opts.Dir, cleanMarker)
	_, statErr := os.Stat(marker)
	crashed := errors.Is(statErr, os.ErrNotExist) && len(rows) > 0
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if crashed {
		e.opts.Log.Warn("the embedded client did not shut down cleanly; verifying its torrents", "torrents", len(rows))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var check []*entry
	for _, row := range rows {
		en := &entry{row: row, baseUp: row.Uploaded, baseDown: row.Downloaded}
		// A row with the .torrent was checked when it was added (or when its metadata arrived),
		// so the files there are its own: resume them. A magnet still without metadata has not
		// been checked yet; it may be one added over the files an earlier removal kept.
		var kept map[string]store.EmbeddedKeptFile
		if len(row.Torrent) == 0 {
			if kept, err = e.keptLocked(ctx, row.InfoHash); err != nil {
				return err
			}
		}
		if err := e.startLocked(en, len(row.Torrent) == 0, kept); err != nil {
			// One bad row must not keep the others (or the service) from starting.
			e.opts.Log.Error("embedded client: cannot restore a torrent", "hash", row.InfoHash, "err", err)
			continue
		}
		e.torrents[en.row.InfoHash] = en
		// A row with a pending verification (row.Verify) is verified by startLocked.
		if crashed && hasInfo(en.t) && !en.row.Verify {
			en.checking = true
			check = append(check, en)
		}
	}
	if len(check) > 0 {
		e.bg.Add(1)
		go func() {
			defer e.bg.Done()
			e.verifyAll(check)
		}()
	}
	return nil
}

func (e *Engine) verifyAll(list []*entry) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-e.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	for _, en := range list {
		err := e.verifyData(ctx, en)
		if err != nil && ctx.Err() == nil {
			e.opts.Log.Warn("embedded client: verify", "hash", en.row.InfoHash, "err", err)
		}
		e.mu.Lock()
		switch {
		case !en.row.Verify:
			en.checking = false
		case err == nil && ctx.Err() == nil && !e.closed && e.torrents[en.row.InfoHash] == en:
			// Every piece was hashed: the completion database is this run's again. Until here
			// the torrent stays "checking" and the row says so, also across a restart.
			en.checking, en.row.Verify = false, false
			if !en.queued && !en.row.Stopped {
				en.t.AllowDataDownload()
			}
			e.saveLocked(en)
		}
		e.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
	}
}

// verifyData hashes every piece of a torrent again, like Torrent.VerifyDataContext, but never
// starts a piece on a closed torrent: the library's Piece.VerifyDataContext then returns with the
// client's lock held (v1.61.0), and the whole engine stops. drop waits for the piece in work.
func (e *Engine) verifyData(ctx context.Context, en *entry) error {
	piece := func(i int) error {
		en.verifyMu.Lock()
		defer en.verifyMu.Unlock()
		select {
		case <-e.stop:
			return errClosed
		case <-en.t.Closed():
			return errors.New("the torrent was removed")
		default:
		}
		return en.t.Piece(i).VerifyDataContext(ctx)
	}
	for i := range en.t.NumPieces() {
		if err := piece(i); err != nil {
			return fmt.Errorf("verifying piece %d: %w", i, err)
		}
	}
	return nil
}

// drop takes the torrent out of the engine, between two pieces of a verification (verifyData).
func (en *entry) drop() {
	en.verifyMu.Lock()
	defer en.verifyMu.Unlock()
	en.t.Drop()
}

// parse reads the torrent of a row: its info hash, the add options and the trackers.
func parse(row store.EmbeddedTorrent) (torrent.AddTorrentOpts, *metainfo.MetaInfo, [][]string, error) {
	var opts torrent.AddTorrentOpts
	switch {
	case len(row.Torrent) > 0:
		if err := torrentfile.CheckDepth(row.Torrent); err != nil {
			return opts, nil, nil, fmt.Errorf("parse .torrent: %w", err)
		}
		mi, err := metainfo.Load(bytes.NewReader(row.Torrent))
		if err != nil {
			return opts, nil, nil, fmt.Errorf("parse .torrent: %w", err)
		}
		opts.InfoHash = mi.HashInfoBytes()
		opts.InfoBytes = mi.InfoBytes
		return opts, mi, mi.UpvertedAnnounceList(), nil
	case row.Magnet != "":
		m, err := metainfo.ParseMagnetUri(row.Magnet)
		if err != nil {
			return opts, nil, nil, fmt.Errorf("parse magnet: %w", err)
		}
		opts.InfoHash = m.InfoHash
		var tr [][]string
		for _, u := range m.Trackers {
			tr = append(tr, []string{u})
		}
		return opts, nil, tr, nil
	}
	return opts, nil, nil, errors.New("neither a .torrent file nor a magnet")
}

// startLocked hands an entry to the engine with a storage at its save path. A stopped entry
// is stopped before the engine knows any peer: the engine ignores AddTorrentOpts'
// DisallowData* (ADR 0003), and the trackers (the first source of peers) are only added for
// torrents that may transfer. fresh: the torrent's files are not this client's yet, and the
// storage refuses it when one of them exists (checkTargets), unless it is one of kept and
// unchanged. With row.Verify (the torrent was added over kept files) the completion database is
// dropped and every piece is hashed once the metadata is there; until that is done the torrent
// is "checking", downloads nothing, and the row keeps Verify, so a restart starts over.
func (e *Engine) startLocked(en *entry, fresh bool, kept map[string]store.EmbeddedKeptFile) error {
	verify := en.row.Verify
	opts, _, trackers, err := parse(en.row)
	if err != nil {
		return err
	}
	hash := opts.InfoHash.HexString()
	if en.row.InfoHash != "" && hash != strings.ToLower(en.row.InfoHash) {
		return fmt.Errorf("the torrent's info hash is %s, not %s", hash, en.row.InfoHash)
	}
	en.row.InfoHash = hash
	en.storage = newFileStorage(en.row.SavePath, e.completion, fresh)
	en.storage.kept, en.storage.verify = kept, verify
	opts.Storage = en.storage
	t, _ := e.cl.AddTorrentOpt(opts)
	en.t, en.trackers, en.checking = t, trackers, verify
	if en.row.Stopped {
		t.DisallowDataDownload()
		t.DisallowDataUpload()
	} else {
		if en.row.Seeded {
			t.DisallowDataUpload()
		}
		if en.row.CompletedAt == nil && !e.mayDownloadLocked(en) {
			en.queued = true
			t.DisallowDataDownload()
		}
		t.AddTrackers(trackers)
	}
	if verify {
		t.DisallowDataDownload() // nothing is written over data that is not hashed yet
	}
	if en.row.Name != "" && t.Info() == nil {
		t.SetDisplayName(en.row.Name)
	}
	e.bg.Add(1)
	go func() {
		defer e.bg.Done()
		select {
		case <-t.GotInfo():
		case <-t.Closed():
			return
		case <-e.stop:
			return
		}
		t.DownloadAll()
		e.gotInfo(en)
		if verify {
			e.verifyAll([]*entry{en})
		}
	}()
	return nil
}

// keptLocked returns the files an earlier removal of the info hash left on disk, by path: they
// are this client's, although no torrent row said so in between.
func (e *Engine) keptLocked(ctx context.Context, hash string) (map[string]store.EmbeddedKeptFile, error) {
	files, err := e.opts.Store.EmbeddedKeptFiles(ctx, e.opts.Instance, hash)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	kept := make(map[string]store.EmbeddedKeptFile, len(files))
	for _, f := range files {
		kept[f.Path] = f
	}
	return kept, nil
}

// refusal is why the storage refused the torrent (an existing file that is not its own, an
// unsafe path), or nil. The tick drops such a torrent from the engine; it stays listed as
// failed until it is removed.
func (en *entry) refusal() error {
	if err := en.storage.refused.Load(); err != nil {
		return *err
	}
	return nil
}

// gotInfo keeps the metadata of a torrent added by magnet, so a restart needs no peer for it.
func (e *Engine) gotInfo(en *entry) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.torrents[en.row.InfoHash] != en {
		return
	}
	en.row.Name = en.t.Name()
	if len(en.row.Torrent) == 0 {
		var buf bytes.Buffer
		mi := en.t.Metainfo()
		if len(en.trackers) > 0 {
			mi.AnnounceList = en.trackers
		}
		if err := mi.Write(&buf); err == nil {
			en.row.Torrent = buf.Bytes()
		}
	}
	e.saveLocked(en)
	if len(en.storage.kept) > 0 {
		// The row (with its .torrent) says whose the files are from here on; a record that
		// lived on would own a path a second time.
		if err := e.opts.Store.ForgetEmbeddedFiles(context.Background(), e.opts.Instance, en.row.InfoHash); err != nil {
			e.opts.Log.Warn("embedded client: forget kept files", "hash", en.row.InfoHash, "err", err)
		}
	}
}

// mayDownloadLocked reports whether max_active leaves room for one more downloading torrent.
func (e *Engine) mayDownloadLocked(en *entry) bool {
	if e.opts.MaxActive <= 0 {
		return true
	}
	n := 0
	for _, o := range e.torrents {
		if o != en && o.downloadingLocked() {
			n++
		}
	}
	return n < e.opts.MaxActive
}

// downloadingLocked: the torrent takes a download slot.
func (en *entry) downloadingLocked() bool {
	return !en.row.Stopped && !en.queued && en.row.CompletedAt == nil && en.refusal() == nil
}

// Capabilities implements client.Capable.
func (e *Engine) Capabilities() client.Capabilities { return capabilities }

var capabilities = client.Capabilities{Magnet: true, TorrentURL: true, TorrentFile: true, Tags: true,
	Category: true, StoppedAdd: true}

// Add implements client.DownloadClient. A .torrent link is fetched here. A Paused add is
// stopped in the same call, before the engine knows any peer, so there is nothing to poll.
func (e *Engine) Add(ctx context.Context, req client.AddRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.SavePath == "" || !filepath.IsAbs(req.SavePath) {
		return fmt.Errorf("embedded client: save path %q must be an absolute path", req.SavePath)
	}
	file, magnet := req.TorrentFile, req.Magnet
	if len(file) == 0 && magnet == "" {
		if req.URL == "" {
			return errors.New("embedded client: the add names no torrent")
		}
		b, err := torrentfile.Fetch(ctx, e.opts.HTTP, req.URL)
		if err != nil {
			return fmt.Errorf("embedded client: %w", err)
		}
		file = b
	}
	if len(file) > 0 {
		magnet = "" // the file has everything
	}
	category := req.Category
	if category == "" {
		category = e.opts.Category
	}
	en := &entry{row: store.EmbeddedTorrent{Instance: e.opts.Instance, InfoHash: strings.ToLower(req.InfoHash),
		Magnet: magnet, Torrent: file, SavePath: req.SavePath, Tags: slices.Clone(req.Tags),
		Category: category, Stopped: req.Paused, AddedAt: e.opts.Now()}}
	opts, mi, _, err := parse(en.row)
	if err != nil {
		return fmt.Errorf("embedded client: %w", err)
	}
	hash := opts.InfoHash.HexString()
	if en.row.InfoHash != "" && hash != en.row.InfoHash {
		return fmt.Errorf("embedded client: the torrent's info hash is %s, not the release's %s", hash, en.row.InfoHash)
	}
	en.row.InfoHash = hash
	if m, err := metainfo.ParseMagnetUri(magnet); magnet != "" && err == nil {
		en.row.Name = m.DisplayName // until the metadata arrives
	}
	var files []*torrentFile
	if mi != nil {
		if info, err := mi.UnmarshalInfo(); err == nil {
			en.row.Name = info.BestName()
			if files, err = layout(en.row.SavePath, &info); err != nil {
				return fmt.Errorf("embedded client: %w", err)
			}
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errClosed
	}
	if old, ok := e.torrents[hash]; ok && old.refusal() != nil {
		// A refused torrent is only an entry with an error: adding it again is a new try (and a
		// new refusal while the file in its way is still there).
		if err := e.removeLocked(ctx, hash, false); err != nil {
			return err
		}
	}
	if old, ok := e.torrents[hash]; ok {
		// Already there: keep the torrent, but adopt the request's tags so List(tag) finds it.
		row := old.row
		row.Tags = slices.Clone(row.Tags)
		for _, tag := range req.Tags {
			if !slices.Contains(row.Tags, tag) {
				row.Tags = append(row.Tags, tag)
			}
		}
		if len(row.Tags) == len(old.row.Tags) {
			return nil
		}
		if err := e.opts.Store.UpsertEmbeddedTorrent(ctx, row); err != nil {
			return err
		}
		old.row = row
		return nil
	}
	// A new torrent: its files must not exist yet, except the ones an earlier removal of this
	// info hash kept and that are unchanged since ("download again"); those are verified. The
	// storage checks again when a magnet's metadata arrives; for a .torrent the refusal is the
	// add's error.
	kept, err := e.keptLocked(ctx, hash)
	if err != nil {
		return err
	}
	if err := checkTargets(files, kept); err != nil {
		return fmt.Errorf("embedded client: %w", err)
	}
	en.row.Verify = len(kept) > 0
	if err := e.startLocked(en, true, kept); err != nil { //nolint:contextcheck // the torrent's goroutine (and its verify) lives until Close, not for this call
		return fmt.Errorf("embedded client: %w", err)
	}
	if err := e.opts.Store.UpsertEmbeddedTorrent(ctx, en.row); err != nil {
		en.drop()
		return err
	}
	e.torrents[hash] = en
	return nil
}

var errClosed = errors.New("embedded client: shut down")

// hasInfo reports whether the torrent's metadata is complete. Info() != nil is not enough
// before Length, NumPieces or the piece state are read: the torrent library publishes the info
// under its name lock and then caches the length without a lock, and only closes GotInfo after
// that (a data race the race detector caught in TestMagnetGetsMetadataAndKeepsIt).
func hasInfo(t *torrent.Torrent) bool {
	select {
	case <-t.GotInfo():
		return true
	default:
		return false
	}
}

// verified reports whether every piece of a torrent with metadata is complete: checked against
// its hash and written. BytesMissing is no stand-in, it already subtracts the chunks that
// were received but not verified.
func verified(t *torrent.Torrent) bool {
	return hasInfo(t) && t.Stats().PiecesComplete >= t.NumPieces()
}

// List implements client.DownloadClient.
func (e *Engine) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errClosed
	}
	out := []client.Torrent{}
	for _, en := range e.torrents {
		if tag != "" && !slices.Contains(en.row.Tags, tag) {
			continue
		}
		out = append(out, en.snapshotLocked())
	}
	slices.SortFunc(out, func(a, b client.Torrent) int { return strings.Compare(a.Hash, b.Hash) })
	return out, nil
}

func (en *entry) snapshotLocked() client.Torrent {
	t := en.t
	st := t.Stats()
	tr := client.Torrent{
		Hash: en.row.InfoHash, Name: en.row.Name, SavePath: en.row.SavePath, Tags: slices.Clone(en.row.Tags),
		Category: en.row.Category, Stopped: en.row.Stopped || en.row.Seeded, Seeds: st.ConnectedSeeders,
		Downloaded: en.baseDown + st.BytesReadUsefulData.Int64(),
	}
	if err := en.refusal(); err != nil {
		tr.State, tr.ClientState, tr.Error = client.StateFailed, client.ClientStateRefused, err.Error()
		return tr
	}
	if !hasInfo(t) {
		tr.State, tr.ClientState = client.StateQueued, "metadata"
		if en.row.Stopped {
			tr.ClientState = "stopped"
		}
		return tr
	}
	tr.Name = t.Name()
	if tr.SavePath != "" && tr.Name != "" {
		tr.ContentPath = filepath.Join(tr.SavePath, tr.Name)
	}
	if l := t.Length(); l > 0 {
		// BytesCompleted also counts chunks that arrived but are not verified or on disk yet, so
		// it reaches the full length before the last pieces are done: never show 100 % until
		// every piece is verified.
		tr.Progress = min(1, float64(t.BytesCompleted())/float64(l))
		if tr.Progress >= 1 && !verified(t) {
			tr.Progress = math.Nextafter(1, 0)
		}
	} else {
		tr.Progress = 1
	}
	switch {
	case en.checking:
		tr.State, tr.ClientState = client.StateQueued, "checking"
	case tr.Progress >= 1:
		tr.State, tr.ClientState = client.StateCompleted, "seeding"
		if tr.Stopped {
			tr.ClientState = "complete"
		}
	case en.row.Stopped:
		tr.State, tr.ClientState = client.StateQueued, "stopped"
	case en.queued:
		tr.State, tr.ClientState = client.StateQueued, "queued"
	case st.ActivePeers == 0:
		tr.State, tr.ClientState = client.StateStalled, "stalled"
	default:
		tr.State, tr.ClientState = client.StateDownloading, "downloading"
		if en.downRate > 0 {
			tr.ETA = time.Duration(float64(t.BytesMissing()) / en.downRate * float64(time.Second))
		}
	}
	return tr
}

// Remove implements client.DownloadClient. The engine never deletes data: with deleteFiles
// the files the torrent lists are removed here, and the folders they leave empty. Without it
// the files stay this info hash's at this save path, so it can be added there again.
func (e *Engine) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return errClosed
	}
	return e.removeLocked(ctx, strings.ToLower(hash), deleteFiles)
}

func (e *Engine) removeLocked(ctx context.Context, hash string, deleteFiles bool) error {
	en, ok := e.torrents[hash]
	if !ok {
		return nil
	}
	// With the metadata the storage is open: the torrent's files are its own (without it, also
	// for a refused torrent, nothing was written and nothing is deleted).
	info := en.t.Info()
	en.drop()
	<-en.t.Closed()
	delete(e.torrents, hash)
	if info != nil && !deleteFiles {
		// The files as the closed torrent leaves them, one record each, replacing what was
		// recorded for the info hash or for these paths. Before the row goes: a crash in
		// between leaves both, which is harmless.
		files, err := keptFiles(en.row.SavePath, info)
		if err != nil {
			return err
		}
		if err := e.opts.Store.WithTx(ctx, func(tx *store.Tx) error {
			if err := tx.ForgetEmbeddedFiles(ctx, e.opts.Instance, hash); err != nil {
				return err
			}
			for _, f := range files {
				f.Instance, f.InfoHash = e.opts.Instance, hash
				if err := tx.KeepEmbeddedFile(ctx, f); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if err := e.opts.Store.DeleteEmbeddedTorrent(ctx, e.opts.Instance, hash); err != nil {
		return err
	}
	if deleteFiles && info != nil {
		if err := removeFiles(en.row.SavePath, info); err != nil {
			return err
		}
		return e.opts.Store.ForgetEmbeddedFiles(ctx, e.opts.Instance, hash)
	}
	return nil
}

// Pause stops a torrent's transfers.
func (e *Engine) Pause(hash string) error { return e.setStopped(hash, true) }

// Resume lets a paused torrent transfer again (within max_active and the seeding rules).
func (e *Engine) Resume(hash string) error { return e.setStopped(hash, false) }

func (e *Engine) setStopped(hash string, stopped bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	en, ok := e.torrents[strings.ToLower(hash)]
	if !ok {
		return fmt.Errorf("embedded client: no torrent %s", hash)
	}
	if err := en.refusal(); err != nil {
		return fmt.Errorf("embedded client: the torrent was refused: %w", err)
	}
	if en.row.Stopped == stopped {
		return nil
	}
	en.row.Stopped = stopped
	if stopped {
		en.t.DisallowDataDownload()
		en.t.DisallowDataUpload()
		en.queued = false
	} else {
		en.queued = en.row.CompletedAt == nil && !e.mayDownloadLocked(en)
		if !en.queued && !en.row.Verify { // verifyAll allows the download once the data is hashed
			en.t.AllowDataDownload()
		}
		if !en.row.Seeded {
			en.t.AllowDataUpload()
		}
		en.t.AddTrackers(en.trackers)
	}
	return e.opts.Store.UpsertEmbeddedTorrent(context.Background(), en.row)
}

// Verify re-hashes a torrent's data; pieces that fail are downloaded again.
func (e *Engine) Verify(ctx context.Context, hash string) error {
	e.mu.Lock()
	en, ok := e.torrents[strings.ToLower(hash)]
	e.mu.Unlock()
	if !ok {
		return fmt.Errorf("embedded client: no torrent %s", hash)
	}
	return e.verifyData(ctx, en)
}

// AddPeer tells a torrent about a peer ("host:port"). The tests use it in place of a tracker.
func (e *Engine) AddPeer(hash, addr string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	en, ok := e.torrents[strings.ToLower(hash)]
	if !ok {
		return fmt.Errorf("embedded client: no torrent %s", hash)
	}
	p := torrent.PeerInfo{Addr: torrent.StringAddr(addr), Trusted: true}
	en.addedPeers = append(en.addedPeers, p)
	en.t.AddPeers([]torrent.PeerInfo{p})
	return nil
}

// Addrs are the addresses the engine listens on for peers.
func (e *Engine) Addrs() []string {
	var out []string
	for _, l := range e.cl.Listeners() {
		out = append(out, l.Addr().Network()+" "+l.Addr().String())
	}
	return out
}

// Addr is the TCP address peers connect to ("" when there is no TCP listener).
func (e *Engine) Addr() string {
	for _, l := range e.cl.Listeners() {
		if strings.HasPrefix(l.Addr().Network(), "tcp") {
			return l.Addr().String()
		}
	}
	return ""
}

// Close stops the engine, keeps the transfer totals and marks the shutdown clean.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.stop)
	e.mu.Unlock()
	<-e.done
	e.mu.Lock()
	for _, en := range e.torrents {
		e.countLocked(en)
		e.saveLocked(en)
	}
	e.mu.Unlock()
	// The background work ends on e.stop; the torrents are closed only after it (verifyData).
	e.bg.Wait()
	err := e.closeEngine()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(e.opts.Dir, cleanMarker), nil, 0o600)
}

func (e *Engine) closeEngine() error {
	errs := e.cl.Close()
	errs = append(errs, e.completion.Close())
	return errors.Join(errs...)
}

// countLocked folds the session's transfer counters into the row.
func (e *Engine) countLocked(en *entry) {
	st := en.t.Stats()
	en.row.Uploaded = en.baseUp + st.BytesWrittenData.Int64()
	en.row.Downloaded = en.baseDown + st.BytesReadUsefulData.Int64()
}

// saveLocked writes the row; a failure is logged (the next save retries).
//
//nolint:contextcheck // engine state, saved from its own goroutines: no caller's context applies
func (e *Engine) saveLocked(en *entry) {
	en.savedAt = e.opts.Now()
	if err := e.opts.Store.UpsertEmbeddedTorrent(context.Background(), en.row); err != nil {
		e.opts.Log.Warn("embedded client: save torrent state", "hash", en.row.InfoHash, "err", err)
	}
}
