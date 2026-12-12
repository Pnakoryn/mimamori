// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The hint of a failed qBittorrent login says the cause in words, decided from the error's
// type, and names no config key.
func TestQBittorrentHintByCause(t *testing.T) {
	f := newFakes(t)
	const closedURL = "http://127.0.0.1:1"
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-block:
		}
	}))
	t.Cleanup(func() { close(block); slow.Close() })

	for _, tc := range []struct {
		name, url string
		loginOK   bool
		want      string
	}{
		{"refused", closedURL, true, "Nothing answers at " + closedURL + ". Is qBittorrent running, and is its web interface on?"},
		{"timeout", slow.URL, true, "qBittorrent did not answer within 300ms at " + slow.URL + "."},
		{"login", f.qbit.URL, false, "qBittorrent refused the user name or password."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.config(t)
			cfg.QBittorrent.URL = tc.url
			f.loginOK = tc.loginOK
			// The refused case never dials a real port: another listener could take a
			// freed ephemeral port. The dialer refuses that address itself.
			var d net.Dialer
			direct := &http.Client{Timeout: 300 * time.Millisecond, Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if "http://"+addr == closedURL {
					return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
				}
				return d.DialContext(ctx, network, addr)
			}}}
			rep := Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}, CheckTimeout: 300 * time.Millisecond, HTTP: direct})
			res := rep.get(t, "qbittorrent login")
			if res.Status != Fail || !strings.HasPrefix(res.Hint, tc.want) {
				t.Errorf("got %s hint %q, want it to start with %q (detail %q)", res.Status, res.Hint, tc.want, res.Detail)
			}
			for _, bad := range []string{"dial tcp", "qbittorrent.url", "[notify]"} {
				if strings.Contains(res.Hint, bad) {
					t.Errorf("hint %q contains %q", res.Hint, bad)
				}
			}
		})
	}
}

// A check that ran out of time names the service and how long it waited in seconds.
func TestUnreachableTimeoutNamesTheWait(t *testing.T) {
	got := unreachable(context.DeadlineExceeded, "Transmission", "http://nas:9091", "Is it running?", 30*time.Second)
	if !strings.HasPrefix(got, "Transmission did not answer within 30 seconds") || strings.Contains(got, "deadline") {
		t.Errorf("hint %q", got)
	}
}
