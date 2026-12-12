// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestBackupRestoreCommands(t *testing.T) {
	root := t.TempDir()
	data, lib, dir := filepath.Join(root, "data"), filepath.Join(root, "lib"), filepath.Join(root, "bk")
	if err := os.MkdirAll(lib, 0o750); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetSettingJSON(context.Background(), "k", "v1")
	_ = st.Close()
	cfg := filepath.Join(root, "config.toml")
	toml := "listen = \"127.0.0.1:1\"\ndata_dir = '" + data + "'\nlibrary_root = '" + lib + "'\n"
	if err := os.WriteFile(cfg, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--config", cfg, "--to", dir}, &out, &errb); code != 0 {
		t.Fatalf("backup: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "cannot be restored") {
		t.Errorf("no secrets warning:\n%s", out.String())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("backups: %v", entries)
	}
	bk := filepath.Join(dir, entries[0].Name())

	st, _ = store.Open(context.Background(), data)
	_ = st.SetSettingJSON(context.Background(), "k", "v2")
	_ = st.Close()

	// the directory may follow the flags
	out.Reset()
	if code := run([]string{"restore", "--config", cfg, bk}, &out, &errb); code != 0 {
		t.Fatalf("restore: %d %s", code, errb.String())
	}
	st, _ = store.Open(context.Background(), data)
	defer func() { _ = st.Close() }()
	var v string
	_ = st.GetSettingJSON(context.Background(), "k", &v)
	if v != "v1" {
		t.Errorf("k = %q", v)
	}
	if code := run([]string{"restore"}, &out, &errb); code == 0 {
		t.Error("restore without a directory succeeded")
	}
}
