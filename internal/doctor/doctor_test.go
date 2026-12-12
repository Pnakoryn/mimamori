// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

const feedXML = `<?xml version="1.0" encoding="utf-8"?>
<rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa" version="2.0"><channel><title>Nyaa</title>
<item><title>[Grp] Show - 01 (1080p)</title><link>https://nyaa.si/download/1.torrent</link>
<guid isPermaLink="true">https://nyaa.si/view/1</guid><pubDate>Sun, 05 Oct 2025 12:00:00 -0000</pubDate>
<nyaa:seeders>5</nyaa:seeders><nyaa:leechers>1</nyaa:leechers><nyaa:downloads>9</nyaa:downloads>
<nyaa:infoHash>0123456789abcdef0123456789abcdef01234567</nyaa:infoHash><nyaa:categoryId>1_2</nyaa:categoryId>
<nyaa:size>1.0 GiB</nyaa:size><nyaa:trusted>No</nyaa:trusted><nyaa:remake>No</nyaa:remake></item>
</channel></rss>`

type fakes struct {
	anilist, nyaa, qbit *httptest.Server
	nyaaBody            string
	nyaaStatus          int
	loginOK             bool
	defaultSave         string
	categories          string
	torrents            string
}

func newFakes(t *testing.T) *fakes {
	t.Helper()
	f := &fakes{nyaaBody: feedXML, nyaaStatus: 200, loginOK: true, categories: `{}`, torrents: `[]`}
	// Free space is measured on Linux only; the checks see plenty of it unless a test says otherwise.
	oldFree := freeBytes
	t.Cleanup(func() { freeBytes = oldFree })
	freeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	f.anilist = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"Invalid token","status":400}]}`))
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "55")
		_, _ = w.Write([]byte(`{"data":{"Viewer":{"id":7,"name":"alice"}}}`))
	}))
	f.nyaa = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(f.nyaaStatus)
		_, _ = w.Write([]byte(f.nyaaBody))
	}))
	f.qbit = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			if !f.loginOK {
				_, _ = w.Write([]byte("Fails."))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "x", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/webapiVersion":
			_, _ = w.Write([]byte("2.11.2"))
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.0.2"))
		case "/api/v2/app/defaultSavePath":
			_, _ = w.Write([]byte(f.defaultSave))
		case "/api/v2/torrents/categories":
			_, _ = w.Write([]byte(f.categories))
		case "/api/v2/torrents/info":
			_, _ = w.Write([]byte(f.torrents))
		default: // doctor must stay read-only: no add, delete or category creation
			t.Errorf("unexpected qBittorrent call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(func() { f.anilist.Close(); f.nyaa.Close(); f.qbit.Close() })
	return f
}

func (f *fakes) config(t *testing.T) *config.Config {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Show"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.DataDir = storetest.Dir(t)
	cfg.LibraryRoot = root
	cfg.AniList.Token = "good"
	cfg.Nyaa.BaseURL = f.nyaa.URL
	cfg.Nyaa.MinInterval = config.Duration(time.Millisecond) // the nyaa limiter is shared per host: the default 3 s gap would stall every later run
	cfg.QBittorrent.URL = f.qbit.URL
	cfg.QBittorrent.Username = "admin"
	cfg.QBittorrent.Password = "pw"
	cfg.API.MCP = false // the MCP check has its own test (mcp_test.go)
	return &cfg
}

func (f *fakes) run(cfg *config.Config) *Report {
	return Run(context.Background(), Options{Config: cfg, AniListURL: f.anilist.URL})
}

func (r *Report) get(t *testing.T, name string) Result {
	t.Helper()
	for _, res := range r.Results {
		if res.Name == name {
			return res
		}
	}
	t.Fatalf("no check %q in %+v", name, r.Results)
	return Result{}
}

func want(t *testing.T, rep *Report, name string, s Status, detail string) Result {
	t.Helper()
	res := rep.get(t, name)
	if res.Status != s || !strings.Contains(res.Detail, detail) {
		t.Errorf("%s: got %s %q, want %s containing %q", name, res.Status, res.Detail, s, detail)
	}
	if (s == Fail || s == Warn) && res.Hint == "" {
		t.Errorf("%s: %s without a fix hint", name, s)
	}
	// A hint names a form, a field or a Settings page, never a config key or section.
	for _, key := range []string{"path_map", "base_url", "min_interval", "nyaa.filter", "planner.", "token_file", "[", "TOML"} {
		if strings.Contains(res.Hint, key) {
			t.Errorf("%s: hint %q names %q", name, res.Hint, key)
		}
	}
	return res
}

func TestAllGood(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	f.defaultSave = "/downloads"
	rep := f.run(cfg)
	for _, res := range rep.Results {
		if res.Name == "library scan" { // nothing scanned yet
			want(t, rep, "library scan", Warn, "no scanned files")
		} else if res.Status != Pass {
			t.Errorf("%s: %s %q", res.Name, res.Status, res.Detail)
		}
	}
	if rep.Failed() {
		t.Fatal("report failed")
	}
	want(t, rep, "anilist token", Pass, "alice")
	want(t, rep, "anilist rate limit", Pass, "55")
	want(t, rep, "qbittorrent login", Pass, "v5.0.2")
	want(t, rep, "database", Pass, "integrity check ok")
	// doctor must leave no scratch files behind and the library untouched
	for _, dir := range []string{cfg.LibraryRoot, cfg.DataDir} {
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			if strings.HasPrefix(e.Name(), scratchPrefix) {
				t.Errorf("scratch %s left in %s", e.Name(), dir)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.LibraryRoot, "Show")); err != nil {
		t.Errorf("library content touched: %v", err)
	}
	var out bytes.Buffer
	rep.Write(&out)
	if !strings.Contains(out.String(), "[PASS] nyaa") || !strings.Contains(out.String(), "0 failed") {
		t.Errorf("output: %s", out.String())
	}
}

func TestConfigError(t *testing.T) {
	rep := Run(context.Background(), Options{ConfigErr: errors.New("library_root: missing")})
	if len(rep.Results) != 1 || !rep.Failed() {
		t.Fatalf("%+v", rep.Results)
	}
	want(t, rep, "config", Fail, "library_root")
}

func TestAniListFailures(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.AniList.Token = "bad"
	rep := f.run(cfg)
	want(t, rep, "anilist token", Fail, "rejected")

	cfg.AniList.Token = ""
	rep = f.run(cfg)
	want(t, rep, "anilist token", Fail, "no account connected")
	want(t, rep, "anilist rate limit", Skip, "")
}

func TestNyaaFailures(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	f.nyaaBody = "<html><title>DDoS-Guard</title>Checking your browser</html>"
	want(t, f.run(cfg), "nyaa", Fail, "protection")
	f.nyaaBody, f.nyaaStatus = "x", 404
	want(t, f.run(cfg), "nyaa", Fail, "404")
}

func TestQBittorrentLogin(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	f.loginOK = false
	rep := f.run(cfg)
	want(t, rep, "qbittorrent login", Fail, "login failed")
	want(t, rep, "path mapping", Skip, "not logged in")
	want(t, rep, "qbittorrent category", Skip, "")
}

func TestOnlyQBittorrent(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	rep := Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}})
	want(t, rep, "qbittorrent login", Pass, "qBittorrent")
	want(t, rep, "qbittorrent category", Pass, "")
	for _, res := range rep.Results {
		if !strings.Contains(res.Name, "qbittorrent") && res.Name != "path mapping" {
			t.Errorf("unrelated check %q ran", res.Name)
		}
	}
	f.loginOK = false
	if rep := Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}}); !rep.Failed() {
		t.Error("a failed login did not fail the report")
	}
}

func TestCategory(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	want(t, f.run(cfg), "qbittorrent category", Pass, "does not exist yet")
	f.categories = `{"anime":{"name":"anime","savePath":""}}`
	want(t, f.run(cfg), "qbittorrent category", Pass, "exists")
}

func TestPathMapping(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.QBittorrent.PathMap = config.PathMappings{{Local: cfg.LibraryRoot, Remote: "/data/anime"}}

	// The default save path maps onto an existing library folder.
	f.defaultSave = "/data/anime/Show"
	res := want(t, f.run(cfg), "path mapping", Pass, "maps to")
	if !strings.Contains(res.Detail, "/data/anime") {
		t.Errorf("detail: %s", res.Detail)
	}

	// ... onto a folder that does not exist: the mapping is wrong.
	f.defaultSave = "/data/anime/Nope"
	want(t, f.run(cfg), "path mapping", Fail, "does not exist")

	// An earlier download whose folder is missing here.
	f.defaultSave = "/elsewhere"
	f.torrents = `[{"hash":"a","name":"n","state":"uploading","progress":1,"save_path":"/data/anime/Gone"}]`
	want(t, f.run(cfg), "path mapping", Fail, "earlier download")

	// ... and one that exists.
	f.torrents = `[{"hash":"a","name":"n","state":"uploading","progress":1,"save_path":"/data/anime/Show"}]`
	want(t, f.run(cfg), "path mapping", Pass, "1 folders of earlier downloads")

	// library_root outside every mapping.
	cfg.QBittorrent.PathMap = config.PathMappings{{Local: t.TempDir(), Remote: "/other"}}
	want(t, f.run(cfg), "path mapping", Fail, "not covered")

	// A mapping whose local side is missing.
	cfg.QBittorrent.PathMap = config.PathMappings{{Local: filepath.Join(cfg.LibraryRoot, "missing"), Remote: "/x"}}
	want(t, f.run(cfg), "path mapping", Fail, "not an existing directory")
}

// A Windows qBittorrent: a POSIX remote side is flagged, a drive-letter remote maps.
func TestPathMappingWindowsQBittorrent(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)

	cfg.QBittorrent.PathMap = config.PathMappings{{Local: cfg.LibraryRoot, Remote: "/media/anime"}}
	f.defaultSave = `Z:\Anime`
	res := want(t, f.run(cfg), "path mapping", Warn, "Windows-style")
	if !strings.Contains(res.Detail, "/media/anime") || !strings.Contains(res.Hint, `Z:\Anime`) {
		t.Errorf("detail %q, hint %q", res.Detail, res.Hint)
	}

	cfg.QBittorrent.PathMap = config.PathMappings{{Local: cfg.LibraryRoot, Remote: `Z:\Anime`}}
	f.defaultSave = `Z:\Anime\Show`
	res = want(t, f.run(cfg), "path mapping", Pass, "maps to")
	if !strings.Contains(res.Detail, filepath.Join(cfg.LibraryRoot, "Show")) {
		t.Errorf("detail: %s", res.Detail)
	}
}

func TestLibraryRoot(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.LibraryRoot = t.TempDir()
	want(t, f.run(cfg), "library root", Warn, "no sub-folders")
	cfg.LibraryRoot = filepath.Join(t.TempDir(), "gone")
	want(t, f.run(cfg), "library root", Fail, "gone")
}

func TestDataDirNotWritable(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = filepath.Join(file, "sub") // below a regular file, can never be created
	rep := f.run(cfg)
	want(t, rep, "data dir", Fail, "file")
	want(t, rep, "database", Skip, "")
	want(t, rep, "library scan", Skip, "")
}

func TestDownloadDir(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	if rep := f.run(cfg); len(rep.Results) > 0 {
		for _, r := range rep.Results {
			if r.Name == "download dir" {
				t.Fatal("no download_dir, no check")
			}
		}
	}
	cfg.DownloadDir = filepath.Join(t.TempDir(), "gone")
	want(t, f.run(cfg), "download dir", Warn, "does not exist on this machine")

	cfg.DownloadDir = t.TempDir()
	old := freeBytes
	t.Cleanup(func() { freeBytes = old })
	freeBytes = func(string) (uint64, error) { return 100 << 30, nil }
	want(t, f.run(cfg), "download dir", Pass, "100 GiB free")
	freeBytes = func(string) (uint64, error) { return 5 << 30, nil }
	want(t, f.run(cfg), "download dir", Warn, "only 5 GiB")
	freeBytes = func(string) (uint64, error) { return 100 << 20, nil }
	want(t, f.run(cfg), "download dir", Fail, "only 100 MiB")
}

// Files on record but a scan older than the catalog (never recorded here): the check asks for
// a rescan instead of blaming the identification.
func TestLibraryScanNeedsRescan(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, TitleRomaji: "Bocchi the Rock!", Monitored: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertLocalFile(ctx, store.LocalFile{Path: "a/01.mkv", Status: store.FileUnknown, ScannedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	want(t, f.run(cfg), "library scan", Warn, "stored scan was never recorded")
}

// A client configured by a [client] table is tested through its adapter's connection test.
func TestOnlyClientTable(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Transmission-Session-Id") != "sid" {
			w.Header().Set("X-Transmission-Session-Id", "sid")
			w.WriteHeader(http.StatusConflict)
			return
		}
		if _, pass, _ := r.BasicAuth(); pass != "pw" {
			logins.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"result":"success","arguments":{"version":"4.0.5","rpc-version":17}}`))
	}))
	t.Cleanup(srv.Close)
	f := newFakes(t)
	cfg := f.config(t)
	cfg.Client = map[string]any{"type": "transmission", "url": srv.URL, "username": "u"}
	t.Setenv("MIMAMORI_CLIENT_TRANSMISSION_PASSWORD", "pw")
	rep := Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}})
	want(t, rep, "transmission login", Pass, "connected")
	want(t, rep, "path mapping", Pass, "")
	t.Setenv("MIMAMORI_CLIENT_TRANSMISSION_PASSWORD", "wrong")
	rep = Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}})
	want(t, rep, "transmission login", Fail, "login failed")
	want(t, rep, "path mapping", Skip, "")
}

// The built-in client has no login: doctor shows its self-test (data folder, port) instead,
// without starting it.
func TestBuiltinClientProbes(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.Client = map[string]any{"type": "embedded", "bind_address": "127.0.0.1", "listen_port": 0, "dht": false}
	rep := Run(context.Background(), Options{Config: cfg, Only: []string{CheckQBittorrent}})
	want(t, rep, "embedded engine", Pass, "writable")
	want(t, rep, "embedded port", Pass, "is free")
	want(t, rep, "embedded bind", Pass, "127.0.0.1")
	for _, r := range rep.Results {
		if strings.Contains(r.Name, "login") || r.Name == "path mapping" {
			t.Errorf("unexpected step %+v", r)
		}
	}
}
