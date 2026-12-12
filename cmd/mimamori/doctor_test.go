// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestDoctorReportsFailures(t *testing.T) {
	// One fake answers for AniList, nyaa and qBittorrent alike: 401 everywhere.
	args, dataDir := authFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	dir := filepath.ToSlash(dataDir)
	cfg := "library_root = \"" + dir + "\"\ndata_dir = \"" + dir + "\"\n" +
		"[nyaa]\nbase_url = \"" + anilistURL + "\"\n[qbittorrent]\nurl = \"" + anilistURL + "\"\n"
	if err := os.WriteFile(args[2], []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	err := cmdDoctor(args[1:], &out, &errb)
	if err == nil {
		t.Fatalf("expected failure, output:\n%s", out.String())
	}
	for _, s := range []string{"[PASS] config", "[PASS] data dir", "[FAIL] anilist token", "[FAIL] nyaa", "[FAIL] qbittorrent login", "fix:", "failed"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, out.String())
		}
	}
}

func TestDoctorBadConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(path, []byte("bogus = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdDoctor([]string{"--config", path}, &out, &bytes.Buffer{}); err == nil {
		t.Fatal("expected failure")
	}
	if !strings.Contains(out.String(), "[FAIL] config") || !strings.Contains(out.String(), "bogus") {
		t.Fatalf("output: %s", out.String())
	}
}

func TestDoctorJSON(t *testing.T) {
	args, dataDir := authFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	dir := filepath.ToSlash(dataDir)
	cfg := "library_root = \"" + dir + "\"\ndata_dir = \"" + dir + "\"\n" +
		"[nyaa]\nbase_url = \"" + anilistURL + "\"\n[qbittorrent]\nurl = \"" + anilistURL + "\"\n"
	if err := os.WriteFile(args[2], []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdDoctor(append(args[1:], "--json"), &out, &bytes.Buffer{}); err == nil {
		t.Fatal("expected a non-zero exit when a check fails")
	}
	var body struct {
		Failed  bool `json:"failed"`
		Results []struct{ Name, Status, Detail string }
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	if !body.Failed || len(body.Results) == 0 {
		t.Fatalf("body: %+v", body)
	}
	found := false
	for _, r := range body.Results {
		if r.Name == "qbittorrent login" && r.Status == "fail" {
			found = true
		}
	}
	if !found {
		t.Errorf("no failing qbittorrent login in %s", out.String())
	}
}

// TestDoctorUsesStoredSettings verifies that the doctor's config line reports
// the effective (stored) values, not the file values.
func TestDoctorUsesStoredSettings(t *testing.T) {
	// One fake answers for all external services: 401 everywhere.
	args, dataDir := authFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	dir := filepath.ToSlash(dataDir)
	// File has no library_root and no mode — the doctor should fall back to
	// stored values, not print the empty file values.
	cfg := "data_dir = \"" + dir + "\"\n[nyaa]\nbase_url = \"" + anilistURL + "\"\n[qbittorrent]\nurl = \"" + anilistURL + "\"\n"
	if err := os.WriteFile(args[2], []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed the database with stored settings that differ from the file.
	st, err := store.Open(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(context.Background(), "library_root", "/x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettingJSON(context.Background(), "mode", "approve"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = cmdDoctor(args[1:], &out, &bytes.Buffer{})
	// The doctor still fails (no real credentials), but the config line
	// should show the stored values.
	_ = err
	output := out.String()
	if !strings.Contains(output, "library_root /x") {
		t.Errorf("config line should show stored library_root /x:\n%s", output)
	}
	if strings.Contains(output, "dry_run is ON") {
		t.Errorf("should not say dry_run is ON when stored mode is approve:\n%s", output)
	}
}
