// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

func TestUpgradesConfig(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, "a.toml", minimal(dir)), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.Upgrades; u.Enabled || u.CutoffGroupRank != 1 || !u.SkipWatched {
		t.Errorf("defaults = %+v", u)
	}
	cfg, err = Load(write(t, dir, "b.toml", minimal(dir)+"[upgrades]\nenabled = true\ncutoff_resolution = \"720p\"\n"), env(nil))
	if err != nil || !cfg.Upgrades.Enabled || cfg.Upgrades.CutoffResolution != "720p" {
		t.Fatalf("%+v %v", cfg.Upgrades, err)
	}
	for _, body := range []string{
		"[upgrades]\ncutoff_resolution = \"high\"\n",
		"[upgrades]\ncutoff_group_rank = -1\n",
	} {
		if _, err := Load(write(t, dir, "c.toml", minimal(dir)+body), env(nil)); err == nil || !strings.Contains(err.Error(), "upgrades.") {
			t.Errorf("%q: err = %v", body, err)
		}
	}
}
