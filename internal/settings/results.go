// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import "github.com/Pnakoryn/mimamori/internal/rules"

// ModeResult is the outcome of a mode change (PUT /api/mode, set_mode).
type ModeResult struct {
	Mode     string `json:"mode,omitempty"`
	Previous string `json:"previous,omitempty"`
	// NeedsConfirm is set, with Effect, when nothing was changed because the target mode
	// needs confirm: true.
	NeedsConfirm bool   `json:"needs_confirm,omitempty"`
	Effect       string `json:"effect,omitempty"`
}

// DownloadPresetResult is the state after a download preset change (PUT /api/presets/download, set_download_preset).
type DownloadPresetResult struct {
	Preset  string `json:"preset"`
	PerDay  int    `json:"per_day"`
	Looking struct {
		Episodes int `json:"episodes"`
		Series   int `json:"series"`
	} `json:"would_look_for"`
}

// QualityConfirmEffect says what leaving a custom quality setup for preset p replaces.
func QualityConfirmEffect(p rules.Preset) string {
	return "your setup is custom; " + p.Title() + " replaces its rules and ranking"
}
