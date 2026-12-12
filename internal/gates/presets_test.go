// SPDX-License-Identifier: GPL-3.0-or-later

package gates

import (
	"reflect"
	"testing"
)

// The presets map to fixed settings of the three gates, and a configuration maps back to
// the preset that made it.
func TestDownloadPresetsMapToGates(t *testing.T) {
	def := Default()
	cases := []struct {
		name                string
		progress, air, look bool
	}{
		{DownloadAllMissing, false, false, false},
		{DownloadNewOnly, false, true, false},
		{DownloadKeepPace, true, false, true},
	}
	for _, c := range cases {
		got, err := ApplyDownloadPreset(def, c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.ListProgress.Enabled != c.progress || got.AirDate.Enabled != c.air || got.LookAhead.Enabled != c.look {
			t.Errorf("%s: progress %v air %v look-ahead %v", c.name, got.ListProgress.Enabled, got.AirDate.Enabled, got.LookAhead.Enabled)
		}
		if got.ListProgress.Offset != 0 || (c.air && got.AirDate.Days != 14) || (c.look && got.LookAhead.Max != 3) {
			t.Errorf("%s: values %+v %+v %+v", c.name, got.ListProgress, got.AirDate, got.LookAhead)
		}
		if p := DownloadPresetOf(got); p != c.name {
			t.Errorf("%s round-trips to %q", c.name, p)
		}
		// Through the stored patch, as the UI saves it.
		back, err := def.Apply(Diff(def, got))
		if err != nil || DownloadPresetOf(back) != c.name {
			t.Errorf("%s through a patch: %q, %v", c.name, DownloadPresetOf(back), err)
		}
		// Applying it again changes nothing.
		again, _ := ApplyDownloadPreset(got, c.name)
		if !reflect.DeepEqual(again, got) {
			t.Errorf("%s is not idempotent", c.name)
		}
		// Switching away and back keeps nothing of the other presets.
		for _, other := range DownloadPresets {
			mid, _ := ApplyDownloadPreset(got, other)
			end, _ := ApplyDownloadPreset(mid, c.name)
			if DownloadPresetOf(end) != c.name {
				t.Errorf("%s -> %s -> %s ends in %q", c.name, other, c.name, DownloadPresetOf(end))
			}
		}
	}
	if DownloadPresetOf(def) != DownloadAllMissing {
		t.Errorf("a fresh install is %q", DownloadPresetOf(def))
	}
	if _, err := ApplyDownloadPreset(def, "after_progress"); err == nil {
		t.Error("after_progress is not a download preset")
	}
}

func TestDownloadPresetKeepsValuesAndCustom(t *testing.T) {
	c := Default()
	c.AirDate = AirDateGate{Enabled: true, Days: 30}
	if DownloadPresetOf(c) != DownloadNewOnly {
		t.Errorf("30 days is still new only: %q", DownloadPresetOf(c))
	}
	got, _ := ApplyDownloadPreset(Default().withAirDays(30), DownloadNewOnly)
	if got.AirDate.Days != 30 {
		t.Errorf("the chosen window was reset to %d", got.AirDate.Days)
	}
	zero := Default()
	zero.AirDate.Days = 0
	if got, err := ApplyDownloadPreset(zero, DownloadNewOnly); err != nil || got.AirDate.Days != 14 {
		t.Errorf("a window of 0 days: %+v, %v", got.AirDate, err)
	}

	// An existing chain that fits no preset is custom, and is not changed by looking at it.
	for _, mod := range []func(*Config){
		func(c *Config) { c.ListProgress = ListProgressGate{Enabled: true, Offset: 1} },
		func(c *Config) { c.ListProgress.Enabled, c.AirDate.Enabled = true, true },
		func(c *Config) { c.LookAhead.Enabled = true },
		func(c *Config) { c.AirDate.Enabled, c.LookAhead.Enabled = true, true },
	} {
		c := Default()
		mod(&c)
		if DownloadPresetOf(c) != DownloadCustom {
			t.Errorf("%+v is %q, want custom", c, DownloadPresetOf(c))
		}
	}
}

func (c Config) withAirDays(n int) Config {
	c.AirDate.Days = n
	return c
}

func TestOtherGatesCustomised(t *testing.T) {
	if OtherGatesCustomised(Default()) {
		t.Error("a fresh install has no customised gates")
	}
	c, _ := ApplyDownloadPreset(Default(), DownloadKeepPace)
	c.RunCaps = RunCapsGate{Enabled: true, PerDay: 5}
	if OtherGatesCustomised(c) {
		t.Error("presets and caps are not customised gates")
	}
	for _, mod := range []func(*Config){
		func(c *Config) { c.ListStatus.Enabled = true },
		func(c *Config) { c.Format.Movies = false },
	} {
		c := Default()
		mod(&c)
		if !OtherGatesCustomised(c) {
			t.Errorf("%+v should be customised", c)
		}
	}
}

func TestSeriesChoices(t *testing.T) {
	global := Default()
	for _, choice := range SeriesChoices {
		p, err := SeriesChoicePatch(choice)
		if err != nil {
			t.Fatalf("%s: %v", choice, err)
		}
		own := Merge(nil, p)
		if got := SeriesChoiceOf(own); got != choice {
			t.Errorf("%s stored as %v reads back as %q", choice, own, got)
		}
		cfg, err := global.Apply(own)
		if err != nil {
			t.Fatalf("%s: %v", choice, err)
		}
		switch choice {
		case SeriesFollow:
			if own != nil {
				t.Errorf("follow stores %v", own)
			}
		case SeriesNewOnly:
			if DownloadPresetOf(cfg) != DownloadNewOnly {
				t.Errorf("new_only gives %q", DownloadPresetOf(cfg))
			}
		case SeriesNothing:
			if !cfg.ListStatus.Enabled || len(cfg.ListStatus.Statuses) != 0 {
				t.Errorf("nothing gives %+v", cfg.ListStatus)
			}
		}
	}

	// Under a keep-pace global setting, "everything missing" turns the series' gates off.
	keep, _ := ApplyDownloadPreset(global, DownloadKeepPace)
	p, _ := SeriesChoicePatch(SeriesAllMissing)
	cfg, _ := keep.Apply(Merge(nil, p))
	if DownloadPresetOf(cfg) != DownloadAllMissing {
		t.Errorf("series all_missing under keep_pace gives %q", DownloadPresetOf(cfg))
	}

	// A choice replaces the earlier one, keeps the per-gate overrides of diagnostics mode,
	// and "follow" clears the choice again.
	own := Patch{"format": map[string]any{"movies": false}, "air_date": map[string]any{"days": float64(7)}}
	for _, c := range []string{SeriesNewOnly, SeriesNothing, SeriesAllMissing, SeriesFollow} {
		p, _ := SeriesChoicePatch(c)
		own = Merge(own, p)
		if got := SeriesChoiceOf(own); got != c {
			t.Errorf("after %s: %q (%v)", c, got, own)
		}
		if m, _ := own["format"].(map[string]any); m["movies"] != false {
			t.Errorf("after %s the format override is gone: %v", c, own)
		}
		if m, _ := own["air_date"].(map[string]any); m["days"] != float64(7) {
			t.Errorf("after %s the window is gone: %v", c, own)
		}
	}

	// Anything else in these gates is custom.
	for _, own := range []Patch{
		{"look_ahead": map[string]any{"enabled": true}},
		{"air_date": map[string]any{"enabled": true}},
		{"list_status": map[string]any{"enabled": true, "statuses": []any{"CURRENT"}}},
	} {
		if got := SeriesChoiceOf(own); got != SeriesCustom {
			t.Errorf("%v is %q, want custom", own, got)
		}
	}
	if _, err := SeriesChoicePatch("bogus"); err == nil {
		t.Error("an unknown choice is an error")
	}
}
