// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"testing"
)

func TestDefaultDataDir(t *testing.T) {
	for _, tc := range []struct {
		name, goos, home string
		env              map[string]string
		want             string
	}{
		{"linux xdg", "linux", "/home/u", map[string]string{"XDG_DATA_HOME": "/x/data"}, "/x/data/mimamori"},
		{"linux no xdg", "linux", "/home/u", nil, "/home/u/.local/share/mimamori"},
		{"linux relative xdg ignored", "linux", "/home/u", map[string]string{"XDG_DATA_HOME": "rel"}, "/home/u/.local/share/mimamori"},
		{"freebsd", "freebsd", "/home/u", nil, "/home/u/.local/share/mimamori"},
		{"darwin", "darwin", "/Users/u", map[string]string{"XDG_DATA_HOME": "/ignored"}, "/Users/u/Library/Application Support/mimamori"},
		{"windows", "windows", `C:\Users\u`, map[string]string{"LOCALAPPDATA": `C:\Users\u\AppData\Local`}, `C:\Users\u\AppData\Local\mimamori`},
		{"windows no env", "windows", `C:\Users\u`, nil, `C:\Users\u\AppData\Local\mimamori`},
		{"linux no home", "linux", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultDataDir(tc.goos, env(tc.env), tc.home); filepath.ToSlash(got) != filepath.ToSlash(tc.want) {
				t.Errorf("DefaultDataDir = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDataDirRules(t *testing.T) {
	dir := t.TempDir()
	file := write(t, dir, "c.toml", "data_dir = \"/from/file\"\n")
	other := write(t, dir, "o.toml", "")
	t.Setenv("HOME", "/home/u")
	for _, tc := range []struct {
		name, path string
		env        map[string]string
		dir, rule  string
	}{
		{"env wins", file, map[string]string{"MIMAMORI_DATA_DIR": "/from/env"}, "/from/env", RuleEnv},
		{"file", file, nil, "/from/file", RuleFile},
		{"default", other, map[string]string{"XDG_DATA_HOME": "/xdg"}, "/xdg/mimamori", RuleDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(tc.path, env(tc.env))
			if err != nil {
				t.Fatal(err)
			}
			if filepath.ToSlash(cfg.DataDir) != tc.dir || cfg.DataDirRule != tc.rule {
				t.Errorf("DataDir = %q (%s), want %q (%s)", cfg.DataDir, cfg.DataDirRule, tc.dir, tc.rule)
			}
		})
	}
}

// The default listen is not loopback, so auth mode none must not load with it (ADR 0006 §3.2).
func TestAuthNoneNeedsLoopbackListen(t *testing.T) {
	for _, tc := range []struct {
		listen string
		ok     bool
	}{
		{"", false}, {"0.0.0.0:8085", false}, {"[::]:8085", false}, {":8085", false},
		{"127.0.0.1:8085", true}, {"[::1]:8085", true}, {"localhost:8085", true},
	} {
		vars := map[string]string{"MIMAMORI_AUTH_MODE": "none", "MIMAMORI_DATA_DIR": "/d"}
		if tc.listen != "" {
			vars["MIMAMORI_LISTEN"] = tc.listen
		}
		_, err := Load("", env(vars))
		if (err == nil) != tc.ok {
			t.Errorf("listen %q: err = %v, want ok=%v", tc.listen, err, tc.ok)
		}
	}
}
