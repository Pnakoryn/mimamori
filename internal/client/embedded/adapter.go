// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Type is the adapter type (`type = "embedded"`).
const Type = "embedded"

// Credentials are the adapter's secrets: the SOCKS5 proxy's password.
var Credentials = []provider.Credential{
	{Key: "proxy_password", Label: "Proxy password", Kind: provider.CredentialPassword,
		Help: "The password of the SOCKS5 proxy in client.proxy (leave empty when it needs none)."},
}

// Defaults of the `[client]` settings (docs/DESIGN.md, "Embedded client").
const (
	DefaultListenPort = 6881
	DefaultMaxActive  = 5
	DefaultRatio      = 1.0
	DefaultSeedTime   = 7 * 24 * time.Hour
)

// settings are the keys of the `[client]` table that the adapter reads. Pointers tell an
// unset key from a zero. PEX (on) and uTP (off: the pure-Go uTP is slow and the anime swarms'
// libtorrent peers speak TCP) are fixed: no household has a reason to change them
// (docs/OPTIONS.md).
type settings struct {
	Category      string           `toml:"category"`
	ListenPort    *int             `toml:"listen_port"`
	UPnP          bool             `toml:"upnp"`
	DHT           *bool            `toml:"dht"`
	Encryption    string           `toml:"encryption"`
	Proxy         string           `toml:"proxy"`
	BindAddress   string           `toml:"bind_address"`
	BindInterface string           `toml:"bind_interface"`
	DownloadLimit config.ByteSize  `toml:"download_limit"` // per second
	UploadLimit   config.ByteSize  `toml:"upload_limit"`   // per second
	MaxActive     *int             `toml:"max_active"`
	Ratio         *float64         `toml:"ratio"`
	SeedTime      *config.Duration `toml:"seed_time"`
	SeedAction    string           `toml:"seed_action"`
}

// options checks the settings and turns them into Options (without the dependencies).
func (s settings) options() (Options, error) {
	o := Options{Category: s.Category, ListenPort: DefaultListenPort, UPnP: s.UPnP, DHT: true, PEX: true,
		Encryption: s.Encryption, BindAddress: s.BindAddress, BindInterface: s.BindInterface,
		DownloadLimit: int64(s.DownloadLimit), UploadLimit: int64(s.UploadLimit), MaxActive: DefaultMaxActive,
		Ratio: DefaultRatio, SeedTime: DefaultSeedTime, SeedAction: s.SeedAction}
	if s.ListenPort != nil {
		o.ListenPort = *s.ListenPort
	}
	if s.DHT != nil {
		o.DHT = *s.DHT
	}
	if s.MaxActive != nil {
		o.MaxActive = *s.MaxActive
	}
	if s.Ratio != nil {
		o.Ratio = *s.Ratio
	}
	if s.SeedTime != nil {
		o.SeedTime = s.SeedTime.Std()
	}
	switch {
	case o.ListenPort < 0 || o.ListenPort > 65535:
		return o, fmt.Errorf("client.listen_port: %d is not a port", o.ListenPort)
	case o.MaxActive < 0:
		return o, errors.New("client.max_active: must be 0 (no limit) or more")
	case o.Ratio < 0:
		return o, errors.New("client.ratio: must be 0 (no limit) or more")
	case o.SeedTime < 0:
		return o, errors.New("client.seed_time: must be 0 (no limit) or more")
	case o.DownloadLimit < 0 || o.UploadLimit < 0:
		return o, errors.New("client.download_limit and upload_limit: must be 0 (no limit) or more")
	}
	switch o.Encryption {
	case "":
		o.Encryption = EncryptionPrefer
	case EncryptionPrefer, EncryptionRequire, EncryptionOff:
	default:
		return o, fmt.Errorf("client.encryption: %q is not prefer, require or off", o.Encryption)
	}
	switch o.SeedAction {
	case "":
		o.SeedAction = SeedRemove
	case SeedStop, SeedRemove:
	default:
		return o, fmt.Errorf("client.seed_action: %q is not stop or remove", o.SeedAction)
	}
	if s.Proxy != "" {
		px, err := ParseProxy(s.Proxy)
		if err != nil {
			return o, fmt.Errorf("client.%w", err)
		}
		o.Proxy = px
	}
	if o.Proxy != nil && (o.BindAddress != "" || o.BindInterface != "") {
		return o, errors.New("client: set either proxy or bind_address/bind_interface, not both")
	}
	if o.BindAddress != "" && net.ParseIP(o.BindAddress) == nil {
		return o, fmt.Errorf("client.bind_address: %q is not an IP address", o.BindAddress)
	}
	return o, nil
}

// Adapter declares the embedded download client. Building it starts nothing: the engine
// starts on the first call that needs it (or Start), and one engine per data folder serves
// every client built for it in this process.
func Adapter() client.Adapter {
	return client.Adapter{
		Descriptor: provider.Descriptor{
			Kind:        provider.KindClient,
			Type:        Type,
			DisplayName: "Built-in torrent client",
			APIVersion:  client.APIVersion,
			Credentials: Credentials,
		},
		New: func(inst provider.Instance, d provider.Deps) (client.DownloadClient, error) {
			var s settings
			if err := inst.Decode(&s, Credentials...); err != nil {
				return nil, err
			}
			o, err := s.options()
			if err != nil {
				return nil, err
			}
			o.Instance, o.Store, o.Log, o.HTTP, o.Now = inst.Name, d.Store, d.Log, d.HTTP, d.Now
			if d.DataDir != "" {
				o.Dir = filepath.Join(d.DataDir, inst.Name)
			}
			if o.Proxy != nil {
				o.Proxy.Password = func(ctx context.Context) (string, error) { return d.SecretValue(ctx, "proxy_password") }
			}
			if d.Store != nil {
				o.Finished = finishedFrom(d.Store)
			}
			return New(o), nil
		},
	}
}

// finishedFrom answers Options.Finished from the downloads table: a torrent the dispatcher
// does not know is done; a known one once its download is no longer active, with its files
// copied when the dispatcher moved the download to another folder (out of download_dir).
func finishedFrom(st *store.Store) func(ctx context.Context, hash, savePath string) (bool, bool) {
	return func(ctx context.Context, hash, savePath string) (bool, bool) {
		state, path, err := st.DownloadStateOf(ctx, hash)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return true, false
		case err != nil:
			return false, false
		}
		switch state {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
			return false, false
		case store.DownloadCompleted:
			return true, path != "" && filepath.Clean(path) != filepath.Clean(savePath)
		default:
			// Failed, removed: no longer active, so they count as finished.
		}
		return true, false
	}
}

// engines are the running engines of this process, by data folder.
var engines = struct {
	sync.Mutex
	m map[string]*Engine
}{m: map[string]*Engine{}}

// Client is the embedded download client as the registry builds it: the options, and the
// engine of its data folder once started.
type Client struct {
	opts   Options
	closed bool // guarded by engines
}

var (
	_ client.DownloadClient = (*Client)(nil)
	_ client.Capable        = (*Client)(nil)
	_ client.Service        = (*Client)(nil)
	_ client.Prober         = (*Client)(nil)
	_ provider.Checker      = (*Client)(nil)
)

// New returns a client for the options; nothing starts yet.
func New(o Options) *Client {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Client{opts: o}
}

// engine returns the running engine of the client's folder, starting it if needed.
func (c *Client) engine() (*Engine, error) {
	engines.Lock()
	defer engines.Unlock()
	if c.closed {
		return nil, errClosed
	}
	if c.opts.Dir == "" {
		return nil, errors.New("embedded client: data_dir is not set")
	}
	if e := engines.m[c.opts.Dir]; e != nil {
		return e, nil
	}
	e, err := Open(c.opts)
	if err != nil {
		return nil, err
	}
	engines.m[c.opts.Dir] = e
	c.opts.Log.Info("embedded client started", "listen", e.Addrs(), "torrents", len(e.torrents))
	return e, nil
}

// running returns the engine of the client's folder if it runs in this process.
func (c *Client) running() *Engine {
	engines.Lock()
	defer engines.Unlock()
	return engines.m[c.opts.Dir]
}

// Start implements client.Service: it starts the engine, which adds the stored torrents again.
func (c *Client) Start(context.Context) error {
	_, err := c.engine()
	return err
}

// Close implements client.Service: it stops the engine. The client cannot be used after it.
func (c *Client) Close() error {
	engines.Lock()
	e := engines.m[c.opts.Dir]
	delete(engines.m, c.opts.Dir)
	c.closed = true
	engines.Unlock()
	if e == nil {
		return nil
	}
	return e.Close()
}

// Add implements client.DownloadClient.
func (c *Client) Add(ctx context.Context, req client.AddRequest) error {
	e, err := c.engine()
	if err != nil {
		return err
	}
	return e.Add(ctx, req)
}

// List implements client.DownloadClient.
func (c *Client) List(ctx context.Context, tag string) ([]client.Torrent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e, err := c.engine()
	if err != nil {
		return nil, err
	}
	return e.List(ctx, tag)
}

// Remove implements client.DownloadClient.
func (c *Client) Remove(ctx context.Context, hash string, deleteFiles bool) error {
	e, err := c.engine()
	if err != nil {
		return err
	}
	return e.Remove(ctx, hash, deleteFiles)
}

// Capabilities implements client.Capable.
func (c *Client) Capabilities() client.Capabilities { return capabilities }

// Status reports the engine's torrents, when it runs in this process.
func (c *Client) Status() (Status, bool) {
	e := c.running()
	if e == nil {
		return Status{}, false
	}
	return e.Status(), true
}

// String names the client by its data folder.
func (c *Client) String() string { return "built-in torrent client (" + c.opts.Dir + ")" }

// GoString implements fmt.GoStringer for %#v: the options hold a password reader.
func (c *Client) GoString() string { return "&embedded.Client{dir: " + strconv.Quote(c.opts.Dir) + "}" }

// Check implements provider.Checker: the first failing probe.
func (c *Client) Check(ctx context.Context) error {
	for _, p := range c.Probes(ctx) {
		if p.Status == client.ProbeFail {
			return fmt.Errorf("%s: %s", p.Name, p.Detail)
		}
	}
	return nil
}

// Probes implements client.Prober: the data folder, the listen port, and the proxy or the
// bound address. It never starts the engine, so doctor can run next to the service.
func (c *Client) Probes(ctx context.Context) []client.Probe {
	var out []client.Probe
	e := c.running()
	out = append(out, c.probeData(e))
	np, err := plan(c.opts)
	if err != nil {
		return append(out, client.Probe{Name: "network", Status: client.ProbeFail, Detail: err.Error(),
			Hint: "fix client.proxy, client.bind_address or client.bind_interface"})
	}
	out = append(out, c.probePort(ctx, e, np))
	switch np.mode {
	case modeProxy:
		p := client.Probe{Name: "proxy", Status: client.ProbePass}
		if err := socksHandshake(ctx, c.opts.Proxy); err != nil {
			p.Status, p.Detail = client.ProbeFail, fmt.Sprintf("SOCKS5 proxy %s: %v", c.opts.Proxy.Addr, err)
			p.Hint = "check the Proxy field and the proxy password of the built-in client under Settings, Download client"
		} else {
			p.Detail = fmt.Sprintf("SOCKS5 proxy %s accepts us; peers and HTTP trackers go through it (no inbound connections, uTP, DHT, UDP trackers or UPnP)", c.opts.Proxy.Addr)
		}
		out = append(out, p)
	case modeBind:
		p := client.Probe{Name: "bind", Status: client.ProbePass,
			Detail: fmt.Sprintf("every socket from %s", np.bindIP)}
		if c.opts.BindInterface != "" {
			p.Detail += " on interface " + c.opts.BindInterface
			lc := net.ListenConfig{Control: np.control}
			pc, err := lc.ListenPacket(ctx, "udp", net.JoinHostPort(np.bindIP.String(), "0"))
			if err != nil {
				p.Status, p.Detail = client.ProbeFail, err.Error()
				p.Hint = "give the service CAP_NET_RAW (AmbientCapabilities=CAP_NET_RAW in its systemd unit), or use bind_address alone"
			} else {
				_ = pc.Close()
			}
		}
		out = append(out, p)
	}
	return out
}

func (c *Client) probeData(e *Engine) client.Probe {
	p := client.Probe{Name: "engine", Status: client.ProbePass}
	if e != nil {
		st := e.Status()
		p.Detail = fmt.Sprintf("running: %d torrents (%d downloading, %d seeding), data in %s",
			len(st.Torrents), st.Downloading, st.Seeding, c.opts.Dir)
		return p
	}
	if c.opts.Dir == "" {
		p.Status, p.Detail, p.Hint = client.ProbeFail, "data_dir is not set", "set data_dir"
		return p
	}
	if err := os.MkdirAll(c.opts.Dir, 0o750); err != nil {
		p.Status, p.Detail, p.Hint = client.ProbeFail, err.Error(), "data_dir must be writable by the service"
		return p
	}
	f, err := os.CreateTemp(c.opts.Dir, ".probe-*")
	if err != nil {
		p.Status, p.Detail, p.Hint = client.ProbeFail, err.Error(), "data_dir must be writable by the service"
		return p
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	p.Detail = "not running in this process; data in " + c.opts.Dir + " is writable"
	if c.inUse() {
		p.Detail = "the service has it open; data in " + c.opts.Dir
	}
	return p
}

// inUse reports whether another process holds the engine's completion database.
func (c *Client) inUse() bool {
	path := filepath.Join(c.opts.Dir, ".torrent.bolt.db")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: 100 * time.Millisecond, ReadOnly: true})
	if err != nil {
		return errors.Is(err, bolterrors.ErrTimeout)
	}
	_ = db.Close()
	return false
}

func (c *Client) probePort(ctx context.Context, e *Engine, np netPlan) client.Probe {
	p := client.Probe{Name: "port", Status: client.ProbePass}
	reach := fmt.Sprintf("; peers on the internet reach it only if the router forwards TCP port %d here", c.opts.ListenPort)
	if c.opts.UPnP {
		reach = "; UPnP asks the router to forward it"
	}
	switch {
	case np.mode == modeProxy:
		p.Detail = "no inbound connections in proxy mode"
		return p
	case e != nil:
		p.Detail = fmt.Sprintf("listening on %v%s", e.Addrs(), reach)
		return p
	}
	addr := net.JoinHostPort(np.listenHost, portString(c.opts.ListenPort))
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		if c.inUse() {
			p.Detail = fmt.Sprintf("%s is in use by the running service%s", addr, reach)
			return p
		}
		p.Status, p.Detail = client.ProbeFail, fmt.Sprintf("cannot listen on %s: %v", addr, err)
		p.Hint = "another program uses the port: stop it or change the Listen port of the built-in client under Settings, Download client"
		return p
	}
	_ = l.Close()
	p.Detail = fmt.Sprintf("%s is free; the engine listens there when the service runs%s", addr, reach)
	return p
}
