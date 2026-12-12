// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client/embedded"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
)

// builtinEnv is newEnv with the built-in client (loopback only, no DHT) as the download client.
func builtinEnv(t *testing.T) (*env, *embedded.Client) {
	t.Helper()
	e := newEnv(t)
	e.cfg.LibraryRoot = t.TempDir()
	c := embedded.New(embedded.Options{Instance: "embedded", Dir: t.TempDir(), Store: e.st, ListenHost: "127.0.0.1"})
	t.Cleanup(func() { _ = c.Close() })
	e.srv = New(Options{Config: e.cfg, Store: e.st, Runner: e.run, Client: c, Now: func() time.Time { return testNow },
		Canary: dispatch.CanaryOptions{Wait: 5 * time.Second, Poll: 10 * time.Millisecond}})
	t.Cleanup(e.srv.Wait)
	return e, c
}

// The download canary goes through the built-in client like through any other: added stopped,
// checked, removed with its data.
func TestCanaryWithBuiltinClient(t *testing.T) {
	t.Parallel()
	e, c := builtinEnv(t)
	var res dispatch.CanaryResult
	e.do("POST", "/api/debug/canary", map[string]any{"test_torrent": true}, 200, &res)
	if !res.OK {
		t.Fatalf("canary: %+v", res)
	}
	ts, err := c.List(context.Background(), "")
	if err != nil || len(ts) != 0 {
		t.Errorf("left in the client: %+v (%v)", ts, err)
	}
	if rows, _ := e.st.ListEmbeddedTorrents(context.Background(), "embedded"); len(rows) != 0 {
		t.Errorf("left in the database: %+v", rows)
	}
}

func TestTorrentsPage(t *testing.T) {
	t.Parallel()
	e, c := builtinEnv(t)
	if body := e.do("GET", "/torrents", nil, 200, nil).Body.String(); !strings.Contains(body, "not running") {
		t.Errorf("before the start: %s", body)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	body := e.do("GET", "/torrents", nil, 200, nil).Body.String()
	if !strings.Contains(body, "Built-in client") || !strings.Contains(body, "No torrents") {
		t.Errorf("running: %s", body)
	}
	if body := e.do("GET", "/", nil, 200, nil).Body.String(); !strings.Contains(body, `href="/torrents"`) {
		t.Error("the dashboard does not link the torrents")
	}
}

func TestTorrentsPageOnlyWithBuiltinClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do("GET", "/torrents", nil, 404, nil)
	if body := e.do("GET", "/", nil, 200, nil).Body.String(); strings.Contains(body, `href="/torrents"`) {
		t.Error("the dashboard links the torrents of an external client")
	}
}

// The engine registers debug handlers (/debug/vars, ...) on http.DefaultServeMux when it is
// imported. The service must never serve that mux (ADR 0003, "Other risks").
func TestDefaultServeMuxIsNotServed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, p := range []string{"/debug/vars", "/debug/pprof/", "/debug/shared-files"} {
		rec := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", p, nil))
		if rec.Code == http.StatusOK {
			t.Errorf("GET %s = 200: %.200s", p, rec.Body.String())
		}
	}
	if e.srv.Handler() == http.DefaultServeMux {
		t.Error("the handler is http.DefaultServeMux")
	}
}
