// SPDX-License-Identifier: GPL-3.0-or-later

package embedded

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/net/proxy"
)

// Network modes (ADR 0003, "Network").
const (
	modeDirect = "direct" // the engine dials and listens as it likes
	modeProxy  = "proxy"  // every connection through a SOCKS5 proxy; nothing else
	modeBind   = "bind"   // every socket from one address (a VPN's), optionally one interface
)

// DialContext dials a TCP connection.
type DialContext func(ctx context.Context, network, addr string) (net.Conn, error)

// netPlan is how the engine reaches the network.
type netPlan struct {
	mode       string
	listenHost string
	// dial carries every outgoing peer, tracker and web seed connection (proxy and bind).
	dial DialContext
	// listenPacket opens the sockets of UDP trackers (bind: from the address); nil in proxy
	// mode, where UDP trackers are off.
	listenPacket func(network, addr string) (net.PacketConn, error)
	// proxyAddr and bindIP are for the probes.
	proxyAddr string
	bindIP    net.IP
	control   func(network, address string, c syscall.RawConn) error
}

// Proxy is a SOCKS5 proxy for the engine's connections. The password is read for every
// connection, so a change in the web UI applies at once.
type Proxy struct {
	Addr     string // host:port
	Username string
	Password func(ctx context.Context) (string, error)
}

// ParseProxy reads a proxy setting, "socks5://[user@]host:port". A password in the URL is
// refused: it is the credential proxy_password.
func ParseProxy(s string) (*Proxy, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("proxy: %w", err)
	}
	if u.Scheme != "socks5" && u.Scheme != "socks5h" {
		return nil, fmt.Errorf("proxy: only socks5:// is supported, not %q", u.Scheme)
	}
	if _, set := u.User.Password(); set {
		return nil, errors.New("proxy: put the password in the credential proxy_password, not in the URL")
	}
	if u.Hostname() == "" || u.Port() == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("proxy: want socks5://host:port, got %q", u.Redacted())
	}
	return &Proxy{Addr: u.Host, Username: u.User.Username()}, nil
}

func (p *Proxy) dialer(ctx context.Context, forward proxy.Dialer) (proxy.ContextDialer, error) {
	var auth *proxy.Auth
	if p.Username != "" || p.Password != nil {
		auth = &proxy.Auth{User: p.Username}
		if p.Password != nil {
			pass, err := p.Password(ctx)
			if err != nil {
				return nil, fmt.Errorf("proxy password: %w", err)
			}
			auth.Password = pass
		}
		if auth.User == "" && auth.Password == "" {
			auth = nil
		}
	}
	d, err := proxy.SOCKS5("tcp", p.Addr, auth, forward)
	if err != nil {
		return nil, err
	}
	cd, ok := d.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("proxy: the SOCKS5 dialer cannot take a context")
	}
	return cd, nil
}

// plan works out the network mode from the options.
//
//nolint:contextcheck // listenPacket is called by the torrent library, which passes no context
func plan(o Options) (netPlan, error) {
	p := netPlan{mode: modeDirect, listenHost: o.ListenHost}
	bind := o.BindAddress != "" || o.BindInterface != ""
	switch {
	case o.Proxy != nil && bind:
		return p, errors.New("set either proxy or bind_address/bind_interface, not both")
	case o.Proxy != nil:
		px := o.Proxy
		p.mode, p.proxyAddr = modeProxy, px.Addr
		p.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			d, err := px.dialer(ctx, &net.Dialer{Timeout: 20 * time.Second})
			if err != nil {
				return nil, err
			}
			return d.DialContext(ctx, network, addr)
		}
		return p, nil
	case bind:
		ip, err := bindIP(o.BindAddress, o.BindInterface)
		if err != nil {
			return p, err
		}
		control, err := bindControl(o.BindInterface)
		if err != nil {
			return p, err
		}
		p.mode, p.bindIP, p.control, p.listenHost = modeBind, ip, control, ip.String()
		d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}, Control: control, Timeout: 20 * time.Second}
		p.dial = d.DialContext
		lc := net.ListenConfig{Control: control}
		p.listenPacket = func(network, _ string) (net.PacketConn, error) {
			return lc.ListenPacket(context.Background(), network, net.JoinHostPort(ip.String(), "0"))
		}
	}
	return p, nil
}

// bindIP is the address to bind to: bind_address, or the first address of bind_interface
// (IPv4 first).
func bindIP(address, iface string) (net.IP, error) {
	if address != "" {
		ip := net.ParseIP(address)
		if ip == nil {
			return nil, fmt.Errorf("bind_address: %q is not an IP address", address)
		}
		return ip, nil
	}
	ifc, err := net.InterfaceByName(iface)
	if err != nil {
		return nil, fmt.Errorf("bind_interface %q: %w", iface, err)
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil, fmt.Errorf("bind_interface %q: %w", iface, err)
	}
	var v6 net.IP
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLinkLocalUnicast() {
			continue
		}
		if ipn.IP.To4() != nil {
			return ipn.IP, nil
		}
		if v6 == nil {
			v6 = ipn.IP
		}
	}
	if v6 != nil {
		return v6, nil
	}
	return nil, fmt.Errorf("bind_interface %q has no address (is the VPN up?)", iface)
}

// transport is the HTTP transport of trackers and web seeds in proxy and bind mode: every
// connection through dial, never through an environment proxy.
func transport(dial DialContext) *http.Transport {
	return &http.Transport{DialContext: dial, Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
		TLSHandshakeTimeout: 20 * time.Second, IdleConnTimeout: time.Minute}
}

// socksHandshake greets a SOCKS5 proxy and logs in, without asking it to connect anywhere:
// doctor's proxy check.
func socksHandshake(ctx context.Context, px *Proxy) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", px.Addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	} else {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	}
	user, pass := px.Username, ""
	if px.Password != nil {
		if pass, err = px.Password(ctx); err != nil {
			return fmt.Errorf("proxy password: %w", err)
		}
	}
	methods := []byte{5, 1, 0}
	if user != "" || pass != "" {
		methods = []byte{5, 2, 0, 2}
	}
	if _, err := c.Write(methods); err != nil {
		return err
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(c, reply); err != nil {
		return fmt.Errorf("not a SOCKS5 proxy: %w", err)
	}
	switch {
	case reply[0] != 5:
		return errors.New("not a SOCKS5 proxy")
	case reply[1] == 0:
		return nil
	case reply[1] != 2:
		return errors.New("the proxy accepts none of our login methods")
	}
	if len(user) > 255 || len(pass) > 255 {
		return errors.New("proxy user name or password too long")
	}
	msg := append([]byte{1, byte(len(user))}, user...)  //nolint:gosec // G115: both lengths checked <= 255 above
	msg = append(append(msg, byte(len(pass))), pass...) //nolint:gosec // G115: both lengths checked <= 255 above
	if _, err := c.Write(msg); err != nil {
		return err
	}
	if _, err := io.ReadFull(c, reply); err != nil {
		return err
	}
	if reply[1] != 0 {
		return errors.New("the proxy rejected the user name or password")
	}
	return nil
}

func portString(port int) string { return strconv.Itoa(port) }
