// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !dev

package main

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
	"github.com/Pnakoryn/mimamori/internal/web"
)

// A build without the tag `dev` cannot seed: its devDemo is the no-op of dev_off.go (the
// seeding code, internal/demo, is not compiled in; that package's own test covers it), also
// with the variable `make dev` sets.
func TestNoDemoWithoutTheDevTag(t *testing.T) {
	t.Setenv("MIMAMORI_DEV_DEMO", "1")
	ctx := t.Context()
	dir := storetest.Dir(t)
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.DataDir, cfg.LibraryRoot = dir, t.TempDir()
	transport := http.DefaultTransport
	var o web.Options
	if on, err := devDemo(ctx, &cfg, st, slog.Default(), &o); on || err != nil {
		t.Fatalf("devDemo = %v, %v; want false, nil", on, err)
	}
	if all, err := st.ListSeries(ctx); err != nil || len(all) != 0 {
		t.Errorf("%d series after devDemo (%v), want none", len(all), err)
	}
	if o.Client != nil || o.Doctor != nil || http.DefaultTransport != transport {
		t.Error("devDemo changed the web options or the HTTP transport")
	}
	if devBuild {
		t.Error("devBuild is true in a build without the tag dev")
	}
}
