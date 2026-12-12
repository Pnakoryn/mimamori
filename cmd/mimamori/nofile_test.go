// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// serve with no config file and no MIMAMORI_* env creates the per-user data folder, logs the
// rule that picked it and answers GET /setup.
func TestServeWithoutConfigOrEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the default folder is %LOCALAPPDATA% on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "MIMAMORI_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
	var out lockedBuffer // serve keeps logging while the test reads it
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfg, err := loadConfig(fs, filepath.Join(home, "missing.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "share", "mimamori")
	if cfg.DataDir != want || cfg.Listen != "0.0.0.0:8085" {
		t.Fatalf("DataDir = %q, Listen = %q; want %q, 0.0.0.0:8085", cfg.DataDir, cfg.Listen, want)
	}
	cfg.Listen = "127.0.0.1:0" // the default port may be taken on the test machine

	oldListening := listening
	addr := make(chan net.Addr, 1)
	listening = func(a net.Addr) { addr <- a }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, slog.New(slog.NewTextHandler(&out, nil)), io.Discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
		listening = oldListening
	})
	select {
	case a := <-addr:
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+a.String()+"/setup", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /setup = %d, want 200", resp.StatusCode)
		}
	case err := <-done:
		t.Fatalf("serve ended: %v\n%s", err, out.String())
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not listen")
	}
	if st, err := os.Stat(want); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("data folder %s: %v, %v; want mode 0700", want, st, err)
	}
	if !strings.Contains(out.String(), "data folder "+want+" (default for a user)") {
		t.Errorf("start log does not name the data folder and rule:\n%s", out.String())
	}
}

// lockedBuffer is a bytes.Buffer that a running server may write to while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
