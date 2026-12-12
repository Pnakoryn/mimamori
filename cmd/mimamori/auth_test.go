// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

func authFixture(t *testing.T, handler http.HandlerFunc) (args []string, dataDir string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := anilistURL
	anilistURL = srv.URL
	t.Cleanup(func() { anilistURL = old })

	dataDir = storetest.Dir(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg := "library_root = \"" + filepath.ToSlash(dataDir) + "\"\ndata_dir =\"" + filepath.ToSlash(dataDir) + "\"\n[anilist]\nclient_id = \"99\"\n[qbittorrent]\nurl = \"http://localhost:8080\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"anilist", "--config", cfgPath}, dataDir
}

func openTestVault(t *testing.T, st *store.Store, dataDir string) *secrets.Vault {
	t.Helper()
	v, err := secrets.Open(st, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// saveTestToken stores an AniList token the way the web UI does.
func saveTestToken(t *testing.T, dataDir, token string) {
	t.Helper()
	st, err := store.Open(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := anilist.SaveToken(context.Background(), openTestVault(t, st, dataDir), token, "test"); err != nil {
		t.Fatal(err)
	}
}
