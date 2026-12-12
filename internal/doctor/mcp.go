// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"net"
	"net/http"
)

// checkMCP reports whether the MCP endpoint is enabled ([api] mcp) and whether the
// service answers on it. The probe sends no token: a reachable endpoint answers 401.
func (r *runner) checkMCP(ctx context.Context) {
	r.step(ctx, "mcp", func(ctx context.Context) Result {
		if !r.cfg.API.MCP {
			return pass("off ([api] mcp = false): /mcp answers 404")
		}
		host, port, err := net.SplitHostPort(r.cfg.Listen)
		if err != nil {
			return warn("Set listen in the configuration file to an address with a port, e.g. 0.0.0.0:8085.", "listen %q: %v", r.cfg.Listen, err)
		}
		if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
			host = "127.0.0.1"
		}
		url := "http://" + net.JoinHostPort(host, port) + "/mcp"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return warn("", "%v", err)
		}
		resp, err := r.httpClient().Do(req)
		if err != nil {
			return skip("enabled; the service does not answer at " + url + " (not running?)")
		}
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return pass("enabled and reachable at %s (needs a bearer token)", url)
		case http.StatusNotFound:
			return paged(warn("restart the service in the Server panel so the agent endpoint is turned on", "enabled in the config, but %s answers 404", url),
				pageServer, "restart the service so it reads the MCP setting")
		}
		return warn("check what listens on "+r.cfg.Listen, "%s answered %s", url, resp.Status)
	})
}
