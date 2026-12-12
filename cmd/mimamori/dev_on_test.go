// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/demo"
)

// `make dev` end to end: serve with the dev configuration and the demo variable seeds an empty
// database, shows the dashboard of an instance that is set up, runs no scheduled job and
// refuses the process's outgoing HTTP requests.
func TestServeDemo(t *testing.T) {
	t.Setenv(demoEnv, "1")
	t.Setenv("MIMAMORI_DATA_DIR", t.TempDir())
	t.Setenv("MIMAMORI_LISTEN", "127.0.0.1:0")
	// The library folder is stored the way scripts/dev-settings.sh stores it, not set by the file
	// or the environment.
	settingsCmd := func(a []string, o, e *bytes.Buffer) error { return cmdSettings(a, o, e) }
	if _, err := runCmd(t, settingsCmd, "set", "library_root", t.TempDir(), "--if-missing", "--config", "../../deploy/dev/config.toml"); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(flag.NewFlagSet("serve", flag.ContinueOnError), "../../deploy/dev/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	oldListening := listening
	addr := make(chan net.Addr, 1)
	listening = func(a net.Addr) { addr <- a }
	var logs lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, slog.New(slog.NewTextHandler(&logs, nil)), io.Discard) }()
	stop := func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}
	t.Cleanup(func() {
		cancel() // also when the test failed before stop
		listening, http.DefaultTransport = oldListening, transport
	})

	var base string
	select {
	case a := <-addr:
		base = "http://" + a.String()
	case err := <-done:
		t.Fatalf("serve ended: %v\n%s", err, logs.String())
	case <-time.After(30 * time.Second):
		t.Fatal("serve did not listen")
	}
	if _, ok := http.DefaultTransport.(demo.Offline); !ok {
		t.Errorf("http.DefaultTransport is %T, want demo.Offline", http.DefaultTransport)
	}
	// The process refuses its own requests, so the test brings its own transport.
	hc := &http.Client{Transport: &http.Transport{}}
	for path, want := range map[string]string{"/": "Needs you", "/series?status=all": "Hunter x Hunter (2011)",
		"/covers/154587": "PNG", "/ui/health": "qbittorrent login", "/styleguide": "Styleguide"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), want) || strings.Contains(string(body), "Finish setup") {
			t.Errorf("GET %s = %d, want 200 with %q and no \"Finish setup\"", path, resp.StatusCode, want)
		}
	}
	stop()
	out := logs.String()
	if !strings.Contains(out, "seeded the demo data") || !strings.Contains(out, "no scheduled job runs") {
		t.Errorf("the log does not say the demo was seeded and runs no job:\n%s", out)
	}
	for _, bad := range []string{"level=ERROR", "scheduled job=", "run finished", "run failed", "remove them from the file"} {
		if strings.Contains(out, bad) {
			t.Errorf("the log of a demo start contains %q:\n%s", bad, out)
		}
	}
}
