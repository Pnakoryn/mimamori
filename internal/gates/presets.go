// SPDX-License-Identifier: GPL-3.0-or-later

package gates

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
)

// The "what to download" presets of the default UI (docs/adr/0004-ui-tiers.md §4). Each one
// is a setting of three gates: list progress, air-date window and look-ahead limit. Every
// other gate belongs to the "Custom" chain editor (Diagnostics → Download gates), and the run caps are
// a setting of their own. A configuration that matches no preset is Custom and is kept as it is.
const (
	// DownloadAllMissing downloads every missing episode (today's default chain).
	DownloadAllMissing = PresetAllMissing
	// DownloadNewOnly downloads what aired within the air-date window and never backfills.
	DownloadNewOnly = "new_only"
	// DownloadKeepPace downloads what comes after the list progress, at most a look-ahead
	// of unwatched episodes per series.
	DownloadKeepPace = "keep_pace"
	// DownloadCustom is any other configuration of these gates.
	DownloadCustom = PresetCustom
)

// DownloadPresets lists the presets a user can choose, in the order the UI shows them.
var DownloadPresets = []string{DownloadAllMissing, DownloadNewOnly, DownloadKeepPace}

// ValidDownloadPreset reports whether name is a preset a user can choose.
func ValidDownloadPreset(name string) bool { return slices.Contains(DownloadPresets, name) }

// DownloadPresetOf names the preset the three gates of c correspond to. Which values a gate
// has (the number of days, the look-ahead) does not matter, only which gates are on; a list
// progress offset is a custom setting.
func DownloadPresetOf(c Config) string {
	p, a, l := c.ListProgress, c.AirDate, c.LookAhead
	switch {
	case !p.Enabled && !a.Enabled && !l.Enabled:
		return DownloadAllMissing
	case !p.Enabled && a.Enabled && !l.Enabled:
		return DownloadNewOnly
	case p.Enabled && p.Offset == 0 && !a.Enabled && l.Enabled:
		return DownloadKeepPace
	}
	return DownloadCustom
}

// ApplyDownloadPreset returns c with the three gates set as the preset says. Values the user
// already chose (days, look-ahead) stay; a gate that is switched on without a usable value
// gets the default one.
func ApplyDownloadPreset(c Config, name string) (Config, error) {
	def := Default()
	out := c.clone()
	switch name {
	case DownloadAllMissing:
		out.ListProgress.Enabled, out.AirDate.Enabled, out.LookAhead.Enabled = false, false, false
		out.ListProgress.Offset = 0
	case DownloadNewOnly:
		out.ListProgress.Enabled, out.AirDate.Enabled, out.LookAhead.Enabled = false, true, false
		out.ListProgress.Offset = 0
		if out.AirDate.Days < 1 {
			out.AirDate.Days = def.AirDate.Days
		}
	case DownloadKeepPace:
		out.ListProgress.Enabled, out.AirDate.Enabled, out.LookAhead.Enabled = true, false, true
		out.ListProgress.Offset = 0
		if out.LookAhead.Max < 1 {
			out.LookAhead.Max = def.LookAhead.Max
		}
	default:
		return c, fmt.Errorf("gates: unknown download preset %q (want %q, %q or %q)", name,
			DownloadAllMissing, DownloadNewOnly, DownloadKeepPace)
	}
	return out, out.Validate()
}

// OtherGatesCustomised reports whether a gate the presets do not touch (list status, format,
// media server) differs from a fresh install. The UI then says so next
// to the preset.
func OtherGatesCustomised(c Config) bool {
	strip := func(c Config) Config {
		c.ListProgress, c.AirDate, c.LookAhead, c.RunCaps = ListProgressGate{}, AirDateGate{}, LookAheadGate{}, RunCapsGate{}
		return c
	}
	return !reflect.DeepEqual(strip(c), strip(Default()))
}

// A series' own choice of what to download (the default tier of the series page). It is a
// setting of the same gates as the global presets, plus "nothing".
const (
	// SeriesFollow follows the global setting: the series changes none of these gates.
	SeriesFollow = "follow"
	// SeriesAllMissing downloads every missing episode, whatever the global setting says.
	SeriesAllMissing = "all_missing"
	// SeriesNewOnly downloads only new episodes, whatever the global setting says.
	SeriesNewOnly = "new_only"
	// SeriesNothing downloads nothing for the series.
	SeriesNothing = "nothing"
	// SeriesCustom is any other override of these gates, made in the per-gate form of the
	// series page (its engine details).
	SeriesCustom = "custom"
)

// SeriesChoices lists the choices a user can make for a series, in the order the UI shows them.
var SeriesChoices = []string{SeriesFollow, SeriesAllMissing, SeriesNothing, SeriesNewOnly}

// seriesChoiceFields are the fields of the gates a choice sets or clears; the rest of a
// series' patch stays.
var seriesChoiceFields = []struct {
	gate   Name
	fields []string
}{
	{ListProgress, []string{"enabled"}},
	{AirDate, []string{"enabled"}},
	{LookAhead, []string{"enabled"}},
	{ListStatus, []string{"enabled", "statuses"}},
}

// SeriesChoicePatch returns the merge patch (apply it with Merge) that makes the choice a
// series' own: the fields the choice sets are set, the other fields of its gates are
// removed so that the series follows the global setting there.
func SeriesChoicePatch(choice string) (Patch, error) {
	set := map[Name]map[string]any{}
	switch choice {
	case SeriesFollow:
	case SeriesAllMissing:
		set[ListProgress] = map[string]any{"enabled": false}
		set[AirDate] = map[string]any{"enabled": false}
		set[LookAhead] = map[string]any{"enabled": false}
	case SeriesNewOnly:
		set[ListProgress] = map[string]any{"enabled": false}
		set[AirDate] = map[string]any{"enabled": true}
		set[LookAhead] = map[string]any{"enabled": false}
	case SeriesNothing:
		set[ListStatus] = map[string]any{"enabled": true, "statuses": []any{}}
	default:
		return nil, fmt.Errorf("gates: unknown series choice %q", choice)
	}
	p := Patch{}
	for _, g := range seriesChoiceFields {
		m := map[string]any{}
		for _, f := range g.fields {
			m[f] = nil
		}
		for f, v := range set[g.gate] {
			m[f] = v
		}
		p[string(g.gate)] = m
	}
	return p, nil
}

// choiceView flattens the fields of p that a choice sets ("air_date.enabled" to true), as
// JSON would decode them, so that patches compare equal however they were built.
func choiceView(p Patch) map[string]any {
	var decoded map[string]any
	_ = json.Unmarshal(p.JSON(), &decoded)
	out := map[string]any{}
	for _, g := range seriesChoiceFields {
		m, _ := decoded[string(g.gate)].(map[string]any)
		for _, f := range g.fields {
			if v, ok := m[f]; ok && v != nil {
				out[string(g.gate)+"."+f] = v
			}
		}
	}
	return out
}

// SeriesChoiceOf names the choice a series' own patch corresponds to: follow when it
// changes none of the choice's gates, custom when it changes them in another way.
func SeriesChoiceOf(own Patch) string {
	have := choiceView(own)
	if len(have) == 0 {
		return SeriesFollow
	}
	for _, c := range SeriesChoices[1:] {
		want, _ := SeriesChoicePatch(c)
		if reflect.DeepEqual(have, choiceView(want)) {
			return c
		}
	}
	return SeriesCustom
}
