// SPDX-License-Identifier: GPL-3.0-or-later

// Package nonet keeps tests off the internet. The default settings name real services
// (nyaa.si, AniList), so a test that runs a connection check without pointing it at a fake
// would reach them: slow, dependent on the network, and an open connection goleak reports.
package nonet

import (
	"net"
	"net/http"
	"net/url"
)

// Block makes http.DefaultTransport, which every client without its own transport uses,
// send each request that is not to loopback to a proxy on a closed port, where it fails at
// once. Requests to the tests' own httptest servers go through unchanged. Call it from
// TestMain before m.Run. It sets the transport's Proxy, because the proxy environment
// variables are read once, possibly before TestMain runs.
func Block() {
	closed := &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
	http.DefaultTransport.(*http.Transport).Proxy = func(r *http.Request) (*url.URL, error) {
		if h := r.URL.Hostname(); h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil, nil
		}
		return closed, nil
	}
}
