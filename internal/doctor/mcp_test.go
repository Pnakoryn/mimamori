// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPCheck(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	want(t, f.run(cfg), "mcp", Pass, "off")

	cfg.API.MCP = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			t.Errorf("probe asked for %s", r.URL.Path)
		}
		http.Error(w, "no bearer token", http.StatusUnauthorized)
	}))
	cfg.Listen = strings.TrimPrefix(srv.URL, "http://")
	want(t, f.run(cfg), "mcp", Pass, "reachable")
	srv.Close()

	want(t, f.run(cfg), "mcp", Skip, "does not answer")

	notFound := httptest.NewServer(http.NotFoundHandler())
	defer notFound.Close()
	cfg.Listen = strings.TrimPrefix(notFound.URL, "http://")
	want(t, f.run(cfg), "mcp", Warn, "404")

	// listen is a bootstrap key: the hint names the file and links no page.
	cfg.Listen = "8085"
	res := want(t, f.run(cfg), "mcp", Warn, "listen")
	if !strings.Contains(res.Hint, "configuration file") || !strings.Contains(res.Hint, "0.0.0.0:8085") || res.Link != "" {
		t.Errorf("mcp: hint %q, link %q", res.Hint, res.Link)
	}
}
