// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

var testNow = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

// install is a data dir, a library and a config file.
type install struct {
	dataDir, library, download, path string
}

func newInstall(t *testing.T) install {
	t.Helper()
	root := t.TempDir()
	in := install{dataDir: filepath.Join(root, "data"), library: filepath.Join(root, "anime"),
		download: filepath.Join(root, "incoming"), path: filepath.Join(root, "config.toml")}
	for _, d := range []string{in.library, in.download} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Seed(t, in.dataDir)
	return in
}

// configFile is a config file that sets settings, a credential and an instance table.
func (in install) configFile(qbitURL string) string {
	return `listen = "0.0.0.0:8085"
data_dir = "` + in.dataDir + `"
library_root = "` + in.library + `"
download_dir = "` + in.download + `"
mode = "auto"

[qbittorrent]
url = "` + qbitURL + `"
username = "admin"
password = "secret"
path_map = [{ local = "` + in.library + `", remote = "/downloads/anime" }]

[[sources]]
type = "torznab"
name = "prowlarr"
url = "http://prowlarr:9696/1/api"
limit = 50
`
}

func (in install) write(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(in.path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// start is what a command does: load the configuration, open the database, prepare.
func (in install) start(t *testing.T) (*config.Config, *config.Config, *store.Store) {
	t.Helper()
	loaded, err := config.Load(in.path, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), loaded.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eff, err := Prepare(context.Background(), st, loaded, nil, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return loaded, eff, st
}

func TestImportOfAConfigFileOnce(t *testing.T) {
	in := newInstall(t)
	in.write(t, in.configFile("http://10.0.0.50:8080"))
	ctx := context.Background()

	loaded, eff, st := in.start(t)
	// Every setting in force is what the file said.
	for _, k := range loaded.ExplicitSettings() {
		a, _ := loaded.SettingJSON(k)
		b, _ := eff.SettingJSON(k)
		if string(a) != string(b) {
			t.Errorf("%s = %s, the file said %s", k, b, a)
		}
	}
	if eff.QBittorrent.URL != "http://10.0.0.50:8080" || eff.DownloadDir != in.download || eff.LibraryRoot != in.library ||
		len(eff.QBittorrent.PathMap) != 1 || eff.QBittorrent.PathMap[0].Remote != "/downloads/anime" || eff.EffectiveMode() != config.ModeAuto {
		t.Errorf("effective %+v", eff)
	}
	// A number in a table stays an integer (adapters decode the table as TOML).
	if n, ok := eff.Sources[0]["limit"].(int64); !ok || n != 50 {
		t.Errorf("sources limit %#v", eff.Sources[0]["limit"])
	}
	// Secrets and bootstrap keys stay with the file; they are not stored.
	if eff.QBittorrent.Password.Reveal() != "secret" || eff.Listen != "0.0.0.0:8085" {
		t.Errorf("bootstrap/secret lost: %q %q", eff.QBittorrent.Password.Reveal(), eff.Listen)
	}
	m, ok, err := Imported(ctx, st)
	if err != nil || !ok {
		t.Fatalf("marker %v %v", ok, err)
	}
	for _, k := range []string{"library_root", "download_dir", "mode", "qbittorrent.url", "qbittorrent.username", "qbittorrent.path_map", "sources"} {
		if !slices.Contains(m.Keys, k) {
			t.Errorf("marker lacks %s: %v", k, m.Keys)
		}
	}
	for _, k := range m.Keys {
		if k == "qbittorrent.password" || k == "listen" || k == "data_dir" {
			t.Errorf("imported %s", k)
		}
	}
	if m.Source != in.path || len(m.SHA256) != 64 || !m.At.Equal(testNow) {
		t.Errorf("marker %+v", m)
	}
	audit, err := st.ListAudit(ctx, store.AuditFilter{ActionPrefix: "config.import"})
	if err != nil || len(audit) != 1 || audit[0].Actor != "system" || strings.Contains(string(audit[0].Args), "10.0.0.50") ||
		!strings.Contains(string(audit[0].Args), "qbittorrent.url") {
		t.Errorf("audit %+v %v", audit, err)
	}
	_ = st.Close()

	// A second start imports nothing.
	_, _, st = in.start(t)
	if _, imported, err := Import(ctx, st, loaded, testNow.Add(time.Hour)); err != nil || imported {
		t.Errorf("second import: %v %v", imported, err)
	}
	if audit, _ := st.ListAudit(ctx, store.AuditFilter{ActionPrefix: "config.import"}); len(audit) != 1 {
		t.Errorf("audit entries %d", len(audit))
	}
	_ = st.Close()

	// A file edit afterwards is reported, not applied.
	in.write(t, in.configFile("http://10.0.0.99:8080"))
	loaded, eff, _ = in.start(t)
	if eff.QBittorrent.URL != "http://10.0.0.50:8080" {
		t.Errorf("the edit was applied: %q", eff.QBittorrent.URL)
	}
	if ch := Changed(loaded, eff); !slices.Equal(ch, []string{"qbittorrent.url"}) {
		t.Errorf("changed %v", ch)
	}
	w := IgnoredWarning(loaded, eff)
	if !strings.Contains(w, "qbittorrent.url") || !strings.Contains(w, "differs from the stored one") ||
		strings.Contains(w, "10.0.0.99") {
		t.Errorf("warning %q", w)
	}
}

func TestImportWithoutAFileWritesTheMarker(t *testing.T) {
	in := newInstall(t)
	ctx := context.Background()
	loaded, err := config.Load("", func(k string) (string, bool) {
		if k == "MIMAMORI_DATA_DIR" {
			return in.dataDir, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, in.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	m, imported, err := Import(ctx, st, loaded, testNow)
	if err != nil || !imported || len(m.Keys) != 0 || m.Source != "" {
		t.Fatalf("%+v %v %v", m, imported, err)
	}
	// A later file never imports into this database.
	loaded.LibraryRoot = in.library
	if _, imported, _ := Import(ctx, st, loaded, testNow); imported {
		t.Error("imported again")
	}
}

func TestSetValidatesAndApplies(t *testing.T) {
	in := newInstall(t)
	in.write(t, `data_dir = "`+in.dataDir+`"`+"\n")
	_, eff, st := in.start(t)
	ctx := context.Background()
	if _, _, err := Set(ctx, st, eff, "mode", "auto", SetOptions{}); !errors.Is(err, ErrModeChange) {
		t.Errorf("mode without the flag: %v", err)
	}
	for key, bad := range map[string]string{"schedule.track": "0s", "download_dir": "relative", "qbittorrent.url": "ftp://x",
		"listen": "0.0.0.0:1", "qbittorrent.password": "x", "sources": "{not json"} {
		if _, _, err := Set(ctx, st, eff, key, bad, SetOptions{}); err == nil {
			t.Errorf("%s = %q accepted", key, bad)
		}
	}
	v, changed, err := Set(ctx, st, eff, "qbittorrent.path_map", in.library+"=/downloads", SetOptions{})
	if err != nil || !changed || v.Source != SourceStored || !v.Restart || v.Value != in.library+"=/downloads" {
		t.Fatalf("%+v %v %v", v, changed, err)
	}
	if _, changed, _ := Set(ctx, st, eff, "qbittorrent.path_map", in.library+"=/downloads", SetOptions{}); changed {
		t.Error("the same value counted as a change")
	}
	cur, err := Effective(ctx, st, eff)
	if err != nil || len(cur.QBittorrent.PathMap) != 1 || cur.QBittorrent.PathMap[0].Remote != "/downloads" {
		t.Errorf("%+v %v", cur.QBittorrent.PathMap, err)
	}
	if err := Reset(ctx, st, "qbittorrent.path_map"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := Effective(ctx, st, cur); len(cur.QBittorrent.PathMap) != 0 {
		t.Errorf("reset kept %v", cur.QBittorrent.PathMap)
	}
}

func TestSetClientRefusedWhileDownloadsRun(t *testing.T) {
	in := newInstall(t)
	in.write(t, `data_dir = "`+in.dataDir+`"`+"\n")
	_, eff, st := in.start(t)
	ctx := context.Background()
	if err := st.UpsertDownload(ctx, store.Download{InfoHash: "aa", State: store.DownloadDownloading, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	const embeddedClient = `{"type":"embedded"}`
	_, _, err := Set(ctx, st, eff, "client", embeddedClient, SetOptions{})
	var busy *ClientBusyError
	if !errors.As(err, &busy) || !strings.Contains(err.Error(), "1 download is still running in qBittorrent.") {
		t.Fatalf("switch with a running download: %v", err)
	}
	if cur, _ := Effective(ctx, st, eff); cur.Client != nil {
		t.Errorf("client stored: %+v", cur.Client)
	}
	// Not a switch: the type stays qBittorrent.
	if _, _, err := Set(ctx, st, eff, "client", "null", SetOptions{}); err != nil {
		t.Errorf("same client: %v", err)
	}
	if err := st.UpsertDownload(ctx, store.Download{InfoHash: "aa", State: store.DownloadCompleted, AddedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := Set(ctx, st, eff, "client", embeddedClient, SetOptions{}); err != nil || !changed {
		t.Errorf("switch without a running download: %v %v", changed, err)
	}
}
