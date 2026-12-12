// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"flag"
	"log/slog"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// storeRows writes raw settings rows, as the web UI would.
func (e provEnv) storeRows(t *testing.T, rows map[string]any) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, e.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for k, v := range rows {
		if err := st.SetSettingJSON(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettingsGetShowsTheValueInForceAndWhatMasksIt(t *testing.T) {
	e := newProvEnv(t, "")
	e.storeRows(t, map[string]any{
		wanted.SettingGates:  map[string]any{"run_caps": map[string]any{"enabled": true, "per_day": 5}},
		rules.SettingRanking: rules.DefaultRanking([]string{"1080p"}),
	})
	out, err := e.settingsCmd(t, "get", "gates.run_caps.per_day")
	if err != nil || !strings.Contains(out, "gates.run_caps.per_day = 5 ") || !strings.Contains(out, "overridden by the download preset") ||
		!strings.Contains(out, "What to download") {
		t.Fatalf("%v %q", err, out)
	}
	if out, _ = e.settingsCmd(t, "get", "preferences.resolution"); !strings.Contains(out, "preferences.resolution = 1080p ") ||
		!strings.Contains(out, "overridden by") {
		t.Fatalf("%q", out)
	}
	if out, _ = e.settingsCmd(t, "get", "gates.run_caps.per_run"); strings.Contains(out, "overridden") {
		t.Fatalf("a key the preset does not set is marked: %q", out)
	}
}

func TestSettingsSetRefusesAMaskedKey(t *testing.T) {
	e := newProvEnv(t, "")
	e.storeRows(t, map[string]any{
		wanted.SettingGates:  map[string]any{"run_caps": map[string]any{"per_day": 5}},
		rules.SettingRanking: rules.DefaultRanking([]string{"1080p"}),
	})
	for _, c := range [][2]string{{"gates.run_caps.per_day", "9"}, {"preferences.resolution", "720p"}} {
		out, err := e.settingsCmd(t, "set", c[0], c[1])
		if err == nil || !strings.Contains(out, "overridden by") || strings.Contains(out, ": set") {
			t.Errorf("%s: %v %q", c[0], err, out)
		}
	}
	if _, err := e.settingsCmd(t, "set", "gates.run_caps.per_day", "9", "--if-missing"); err != nil {
		t.Errorf("--if-missing on a masked key: %v", err)
	}
	if out, _ := e.settingsCmd(t, "get", "gates.run_caps.per_day"); !strings.Contains(out, "= 5 ") {
		t.Errorf("%q", out)
	}
}

func TestSettingsSetRejectsWhatTheStartWouldRefuse(t *testing.T) {
	e := newProvEnv(t, "")
	for _, c := range [][2]string{
		{"client", `{"type":"rtorrent"}`},
		{"client", `{"type":"transmission"}`},
		{"preferences.resolution", "4k,banana"},
		{"planner.feed_interval", "1s"},
	} {
		out, err := e.settingsCmd(t, "set", c[0], c[1])
		if err == nil {
			t.Errorf("%s = %s accepted: %q", c[0], c[1], out)
		}
		if got, _ := e.settingsCmd(t, "get", c[0]); !strings.Contains(got, "(default") {
			t.Errorf("%s stored: %q", c[0], got)
		}
	}
	if out, err := e.settingsCmd(t, "set", "client", `{"type":"transmission","url":"http://10.0.0.7:9091/transmission/rpc"}`); err != nil {
		t.Errorf("a complete client: %v %q", err, out)
	}
}

func TestSettingsWorkWithOneUndecodableRow(t *testing.T) {
	e := newProvEnv(t, "")
	e.storeRows(t, map[string]any{"schedule.track": true}) // a duration is not a boolean
	out, err := e.settingsCmd(t, "get", "base_url")
	if err != nil {
		t.Fatalf("get of another key: %v %q", err, out)
	}
	if out, err = e.settingsCmd(t, "get", "schedule.track"); err != nil || !strings.Contains(out, "unreadable") {
		t.Fatalf("get of the bad key: %v %q", err, out)
	}
	if out, err = e.settingsCmd(t, "set", "base_url", "http://10.0.0.5:8085"); err != nil {
		t.Fatalf("set of another key: %v %q", err, out)
	}
	// The repair: even the value in force (the default) is written.
	if out, err = e.settingsCmd(t, "set", "schedule.track", "1m"); err != nil {
		t.Fatalf("repair: %v %q", err, out)
	}
	if out, _ = e.settingsCmd(t, "get", "schedule.track"); strings.Contains(out, "unreadable") || !strings.Contains(out, "1m0s (stored)") {
		t.Fatalf("not repaired: %q", out)
	}
}

func TestStartStopsOnAnInvalidBootstrapFile(t *testing.T) {
	e := newProvEnv(t, "[client]\ntype = \"rtorrent\"\n")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	configPath := addConfigFlag(fs)
	if err := fs.Parse([]string{"--config", e.cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		t.Fatal(err)
	}
	st, _, err := openStore(context.Background(), cfg)
	if err == nil {
		_ = st.Close()
		t.Fatal("a bad [client] in the config file did not stop the start")
	}
	if !strings.Contains(err.Error(), "rtorrent") {
		t.Errorf("error: %v", err)
	}
}

func TestStartLeavesAnInvalidStoredIntegrationOff(t *testing.T) {
	e := newProvEnv(t, "")
	e.storeRows(t, map[string]any{"client": map[string]any{"type": "rtorrent"}})
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	configPath := addConfigFlag(fs)
	if err := fs.Parse([]string{"--config", e.cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	vault, err := openVault(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	orc, dl, _, err := newPipeline(cfg, st, vault, log)
	if err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	defer orc.Close(notifyDrain)
	defer closeClient(dl, log)
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "rtorrent") ||
		!strings.Contains(logs.String(), "settings set client") {
		t.Errorf("no warning: %q", logs.String())
	}

	// The doctor says so too, with the repair hint.
	var out bytes.Buffer
	_ = cmdDoctor([]string{"--config", e.cfgPath}, &out, &bytes.Buffer{})
	if !strings.Contains(out.String(), "stored client") || !strings.Contains(out.String(), "settings set client") ||
		strings.Contains(out.String(), "[client]") {
		t.Errorf("doctor:\n%s", out.String())
	}
}

// The cutoff is checked against the effective (stored) ranking, here a hand-made
// [720p, 480p], not against preferences.resolution.
func TestCutoffIsCheckedAgainstTheStoredRanking(t *testing.T) {
	e := newProvEnv(t, "")
	small := rules.DefaultRanking([]string{"720p", "480p"})
	e.storeRows(t, map[string]any{rules.SettingRanking: small})
	if out, err := e.settingsCmd(t, "set", "upgrades.cutoff_resolution", "1080p"); err == nil || !strings.Contains(out+err.Error(), "720p, 480p") {
		t.Errorf("1080p is not in the ranking but was accepted: %v %q", err, out)
	}
	if out, err := e.settingsCmd(t, "set", "upgrades.cutoff_resolution", "720p"); err != nil {
		t.Errorf("720p is in the ranking: %v %q", err, out)
	}
}

// A stored cutoff the ranking does not contain is logged at start.
func TestStartWarnsOfAStoredCutoffOutsideTheRanking(t *testing.T) {
	e := newProvEnv(t, "")
	if out, err := e.settingsCmd(t, "set", "upgrades.cutoff_resolution", "1080p"); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	e.storeRows(t, map[string]any{rules.SettingRanking: rules.DefaultRanking([]string{"720p"})})
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	configPath := addConfigFlag(fs)
	if err := fs.Parse([]string{"--config", e.cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var logs bytes.Buffer
	warnCutoff(ctx, st, cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "1080p") {
		t.Errorf("no warning: %q", logs.String())
	}
}
