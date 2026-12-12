// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// A cutoff the stored ranking does not contain is reported: the config load cannot check it
// .
func TestRunWarnsOfACutoffOutsideTheStoredRanking(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.Upgrades.CutoffResolution = "1080p"
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	opts := Options{Config: cfg, Store: st, AniListURL: f.anilist.URL, HTTP: f.anilist.Client()}
	if rep := Run(ctx, opts); len(results(rep, "stored upgrades.cutoff_resolution")) != 0 {
		t.Fatal("a cutoff in the default ranking is reported")
	}
	if err := st.SetSettingJSON(ctx, rules.SettingRanking, rules.DefaultRanking([]string{"720p", "480p"})); err != nil {
		t.Fatal(err)
	}
	want(t, Run(ctx, opts), "stored upgrades.cutoff_resolution", Warn, "720p, 480p")
}

// The doctor of the web UI gets the configuration the service booted with and the open store:
// it reports what is stored (library, mode), not what the service booted with.
func TestRunReportsTheStoredLibraryAndMode(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	boot := cfg.LibraryRoot
	cfg.LibraryRoot = "" // as booted: the wizard stored the library afterwards
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for k, v := range map[string]any{"library_root": boot, "mode": "approve"} {
		if err := st.SetSettingJSON(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	rep := Run(ctx, Options{Config: cfg, Store: st, AniListURL: f.anilist.URL, HTTP: f.anilist.Client()})
	res := want(t, rep, "config", Pass, "library_root "+boot)
	if want := "mode is approve"; !strings.Contains(res.Detail, want) || strings.Contains(res.Detail, "dry_run is ON") {
		t.Errorf("config: %s", res.Detail)
	}
}

// An unusable integration in the config file stops the start, so the doctor fails on it and
// imports nothing, instead of calling the file valid.
func TestRunFailsOnAnUnusableIntegrationInTheConfigFile(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	cfg.Client = map[string]any{"type": "rtorrent"}
	rep := Run(context.Background(), Options{Config: cfg, AniListURL: f.anilist.URL})
	want(t, rep, "config", Fail, "client")
	for _, r := range rep.Results {
		if r.Name == "stored client" || (r.Name == "config" && r.Status == Pass) {
			t.Errorf("unexpected %s %s: %s", r.Name, r.Status, r.Detail)
		}
	}
}

func TestRunWarnsOfAStoredIntegrationItSkips(t *testing.T) {
	f := newFakes(t)
	cfg := f.config(t)
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.SetSettingJSON(ctx, "client", map[string]any{"type": "rtorrent"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(ctx, "schedule.track", true); err != nil { // does not decode
		t.Fatal(err)
	}
	rep := Run(ctx, Options{Config: cfg, Store: st, AniListURL: f.anilist.URL})
	res := want(t, rep, "stored client", Warn, "rtorrent")
	if !strings.Contains(res.Hint, "Settings, Download client") {
		t.Errorf("hint: %s", res.Hint)
	}
	wantPage(t, res, "/settings/client", "mimamori settings set client")
	res = want(t, rep, "stored settings", Warn, "schedule.track")
	wantPage(t, res, "/settings/system", "mimamori settings set <key>")
}
