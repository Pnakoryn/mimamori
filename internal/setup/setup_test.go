// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func TestReadinessAndLatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	vault, err := secrets.New(st, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	c := &Checker{Config: &cfg, Store: st, Secrets: vault, Now: func() time.Time { return time.Unix(1, 0) }}

	got, err := c.Status(ctx)
	if err != nil || got.Complete || !slices.Equal(got.Missing, []string{Admin, List, Client, Library}) {
		t.Fatalf("fresh install: %+v %v", got, err)
	}
	if err := st.SetAdminPasswordHash(ctx, "hash", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := vault.Set(ctx, "anilist.token", "tok", "test"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := settings.SetMany(ctx, st, c.Config, map[string]string{
		"qbittorrent.url": "http://q:8080", "qbittorrent.username": "admin", "library_root": dir}); err != nil {
		t.Fatal(err)
	}
	if got, _ = c.Status(ctx); !got.Complete || len(got.Missing) != 0 {
		t.Fatalf("ready install: %+v", got)
	}
	if done, _ := c.Latched(ctx); !done {
		t.Fatal("not latched")
	}
	// A later breakage does not undo the latch, but Live sees it.
	if err := vault.Clear(ctx, "anilist.token", "test"); err != nil {
		t.Fatal(err)
	}
	if got, _ = c.Status(ctx); !got.Complete {
		t.Fatalf("latch lost: %+v", got)
	}
	if live, _ := c.Live(ctx); live.Complete || !slices.Equal(live.Missing, []string{List}) {
		t.Fatalf("live: %+v", live)
	}
}

func TestCheckFolder(t *testing.T) {
	dir := t.TempDir()
	if err := CheckFolder(dir); err != nil {
		t.Fatalf("a writable folder: %v", err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("the write test left %v (%v)", left, err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{file: "is not a folder", filepath.Join(dir, "nope"): "does not exist"} {
		if err := CheckFolder(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckFolder(%s) = %v, want %q", path, err, want)
		}
	}
}
