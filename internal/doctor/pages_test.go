// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// wantPage checks that res's hint names a page and no command, links link, and that the
// command line still prints cli instead (when empty, that there is no CLIHint).
func wantPage(t *testing.T, res Result, link, cli string) {
	t.Helper()
	if strings.Contains(res.Hint, "mimamori ") || strings.Contains(res.Hint, "`") {
		t.Errorf("%s: hint %q names a command", res.Name, res.Hint)
	}
	if strings.Contains(res.Hint, "configuration file") {
		t.Errorf("%s: hint %q names the configuration file", res.Name, res.Hint)
	}
	if res.Link != link {
		t.Errorf("%s: link %q, want %q", res.Name, res.Link, link)
	}
	var out bytes.Buffer
	(&Report{Results: []Result{res}}).Write(&out)
	if cli != "" && !strings.Contains(out.String(), cli) {
		t.Errorf("%s: terminal output lacks %q:\n%s", res.Name, cli, out.String())
	}
	if cli == "" && res.CLIHint != "" {
		t.Errorf("%s: CLIHint %q, want none", res.Name, res.CLIHint)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "mimamori ") {
		t.Errorf("%s: JSON names a command: %s", res.Name, b)
	}
}

// openSeeded opens the store of cfg; the caller closes it.
func openSeeded(t *testing.T, cfg *config.Config) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestHintsNamePagesNotCommands(t *testing.T) {
	ctx := context.Background()
	f := newFakes(t)

	t.Run("anilist token", func(t *testing.T) {
		cfg := f.config(t)
		cfg.AniList.Token = "bad"
		wantPage(t, want(t, f.run(cfg), "anilist token", Fail, "rejected"), "/settings/lists#c-anilist", "")
	})

	t.Run("no scanned files", func(t *testing.T) {
		cfg := f.config(t)
		wantPage(t, want(t, f.run(cfg), "library scan", Warn, "no scanned files"), "/plan", "")
	})

	t.Run("rescan needed", func(t *testing.T) {
		cfg := f.config(t)
		st := openSeeded(t, cfg)
		if err := st.UpsertLocalFile(ctx, store.LocalFile{Path: "a/01.mkv", Status: store.FilePresent, ScannedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		wantPage(t, want(t, f.run(cfg), "library scan", Warn, "stored scan"), "/plan", "")
	})

	t.Run("mostly unknown", func(t *testing.T) {
		cfg := f.config(t)
		st := openSeeded(t, cfg)
		if err := st.UpsertLocalFile(ctx, store.LocalFile{Path: "a/01.mkv", Status: store.FileUnknown, ScannedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(library.ScanState{At: time.Now(), Catalog: library.CatalogSignature(nil)})
		if err := st.CacheSet(ctx, "library:scan", b, 0); err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		wantPage(t, want(t, f.run(cfg), "library scan", Warn, "that looks wrong"), "/plan", "")
	})

	t.Run("config file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte("mode = \"approve\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path, func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		base := f.config(t)
		cfg.DataDir, cfg.LibraryRoot, cfg.AniList.Token = base.DataDir, base.LibraryRoot, base.AniList.Token
		cfg.Nyaa.BaseURL, cfg.QBittorrent = base.Nyaa.BaseURL, base.QBittorrent
		cfg.API.MCP = false
		st := openSeeded(t, cfg)
		defer func() { _ = st.Close() }()
		if _, _, err := settings.Import(ctx, st, cfg, time.Now()); err != nil {
			t.Fatal(err)
		}
		rep := Run(ctx, Options{Config: cfg, Store: st, AniListURL: f.anilist.URL})
		wantPage(t, want(t, rep, "config file", Warn, "mode"), "/settings", "mimamori settings set")
	})

	t.Run("mcp", func(t *testing.T) {
		cfg := f.config(t)
		cfg.API.MCP = true
		notFound := httptest.NewServer(http.NotFoundHandler())
		defer notFound.Close()
		cfg.Listen = strings.TrimPrefix(notFound.URL, "http://")
		wantPage(t, want(t, f.run(cfg), "mcp", Warn, "404"), "/settings/system#server", "restart the service so it reads the MCP setting")
	})

	// The integrations in the file that cannot be used stop Run before these checks, so they run
	// on their own, with the settings the web UI stored.
	check := func(cfg *config.Config, fn func(*runner, context.Context)) *Report {
		r := &runner{o: Options{CheckTimeout: 5 * time.Second}, cfg: cfg, rep: &Report{}}
		fn(r, ctx)
		return r.rep
	}
	for _, tc := range []struct {
		name, check, detail, link string
		status                    Status
		set                       func(*config.Config)
		run                       func(*runner, context.Context)
	}{
		{"anilist settings", "anilist token", "", "/settings/lists#c-anilist", Fail,
			func(c *config.Config) { c.AniList.Statuses = []string{"BOGUS"} }, (*runner).checkAniList},
		{"list settings", "lists", "", "/settings/lists", Fail,
			func(c *config.Config) { c.Lists = []map[string]any{{"type": "bogus"}} }, (*runner).checkLists},
		{"list instance", "list myanimelist", "", "/settings/lists#c-lists-myanimelist", Fail,
			func(c *config.Config) { c.Lists = []map[string]any{{"type": "myanimelist", "bogus": 1}} }, (*runner).checkLists},
		{"media server settings", "media servers", "", "/settings/library#media-server", Fail,
			func(c *config.Config) { c.MediaServers = []map[string]any{{"type": "bogus"}} }, (*runner).checkMediaServers},
		{"media server instance", "media server home", "", "/settings/library#media-server", Fail,
			func(c *config.Config) {
				c.MediaServers = []map[string]any{{"type": "jellyfin", "name": "home", "bogus": 1}}
			}, (*runner).checkMediaServers},
		{"nyaa address", "nyaa", "", "/settings/sources#c-sources-nyaa", Fail,
			func(c *config.Config) { c.Nyaa.BaseURL = "::" }, (*runner).checkNyaa},
		{"client settings", "client", "", "/settings/client", Fail,
			func(c *config.Config) { c.Client = map[string]any{"bogus": 1} }, (*runner).checkQBittorrent},
		{"client instance", "transmission login", "", "/settings/client", Fail,
			func(c *config.Config) { c.Client = map[string]any{"type": "transmission", "bogus": 1} }, (*runner).checkQBittorrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.config(t)
			tc.set(cfg)
			wantPage(t, want(t, check(cfg, tc.run), tc.check, tc.status, tc.detail), tc.link, "")
		})
	}

	t.Run("nyaa protection page and empty feed", func(t *testing.T) {
		cfg := f.config(t)
		defer func(body string) { f.nyaaBody = body }(f.nyaaBody)
		f.nyaaBody = "<html><title>DDoS-Guard</title>Checking your browser</html>"
		res := want(t, f.run(cfg), "nyaa", Fail, "protection")
		wantPage(t, res, "/settings/sources#c-sources-nyaa", "")
		if !strings.Contains(res.Hint, "Pause between requests") || !strings.Contains(res.Hint, "Address") {
			t.Errorf("hint %q names no field", res.Hint)
		}
		f.nyaaBody = `<?xml version="1.0"?><rss version="2.0"><channel></channel></rss>`
		res = want(t, f.run(cfg), "nyaa", Warn, "feed is empty")
		wantPage(t, res, "/settings/sources#c-sources-nyaa", "")
		if !strings.Contains(res.Hint, "Category") || !strings.Contains(res.Hint, "Filter") {
			t.Errorf("hint %q names no field", res.Hint)
		}
	})

	t.Run("library folder", func(t *testing.T) {
		cfg := f.config(t)
		cfg.LibraryRoot = t.TempDir()
		res := want(t, f.run(cfg), "library root", Warn, "no sub-folders")
		wantPage(t, res, "/settings/library#folders", "mimamori settings set library_root")
		if !strings.Contains(res.Hint, "Library folder") {
			t.Errorf("hint %q", res.Hint)
		}
		cfg.LibraryRoot = filepath.Join(t.TempDir(), "gone")
		wantPage(t, want(t, f.run(cfg), "library root", Fail, "gone"), "/settings/library#folders", "bind mount")
	})

	t.Run("download folder", func(t *testing.T) {
		cfg := f.config(t)
		cfg.DownloadDir = filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(cfg.DownloadDir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		res := want(t, f.run(cfg), "download dir", Fail, "not a directory")
		wantPage(t, res, "/settings/library#folders", "mimamori settings set download_dir")
		if !strings.Contains(res.Hint, "Download folder") {
			t.Errorf("hint %q", res.Hint)
		}
	})

	t.Run("stored settings", func(t *testing.T) {
		for key, link := range map[string]string{"nyaa.filter": "/settings/sources", "folder_template": "/settings/library"} {
			cfg := f.config(t)
			st := openSeeded(t, cfg)
			if err := st.SetSettingJSON(ctx, key, map[string]int{"x": 1}); err != nil { // decodes into neither
				t.Fatal(err)
			}
			rep := Run(ctx, Options{Config: cfg, Store: st, AniListURL: f.anilist.URL})
			_ = st.Close()
			res := want(t, rep, "stored settings", Warn, key)
			wantPage(t, res, link, "mimamori settings set <key>")
			if !strings.Contains(res.Hint, "under Settings, ") {
				t.Errorf("hint %q names no page", res.Hint)
			}
		}
	})

	t.Run("notifications", func(t *testing.T) {
		cfg := f.config(t)
		rep := Run(ctx, Options{Config: cfg, Only: []string{CheckNotify}})
		wantPage(t, want(t, rep, "notifications", Fail, "no notification channel"), "/settings", "")
	})
}

func TestSettingPage(t *testing.T) {
	for key, want := range map[string]string{
		"anilist.statuses": "/settings/lists", "household.members": "/settings/lists", "lists": "/settings/lists",
		"qbittorrent.url": "/settings/client", "client": "/settings/client",
		"nyaa.filter": "/settings/sources", "animetosho.base_url": "/settings/sources", "sources": "/settings/sources",
		"planner.category": "/settings/sources",
		"library_root":     "/settings/library", "download_dir": "/settings/library", "archive_root": "/settings/library",
		"folder_template": "/settings/library", "min_free_space": "/settings/library", "organise.mode": "/settings/library",
		"media_servers": "/settings/library",
		"notify.events": "/settings/notifications",
		"mode":          "/settings/downloads", "approval.timeout": "/settings/downloads", "gates.order": "/settings/downloads",
		"wanted": "/settings/downloads", "dispatch.max": "/settings/downloads",
		"preferences.languages": "/settings/quality", "upgrades.enabled": "/settings/quality",
		"api.mcp": "/settings/system", "auth.mode": "/settings/system", "backup.keep": "/settings/system",
		"base_url": "/settings/system", "schedule.track": "/settings/system", "planner.feed_interval": "/settings/system",
		"planner.other": "/settings", "model": "/settings", "unknown": "/settings",
	} {
		if got := settingPage(key); got != want {
			t.Errorf("settingPage(%q) = %q, want %q", key, got, want)
		}
	}
}
