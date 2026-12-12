// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The shared methods behind PUT /api/mode, PUT /api/presets/download and
// PUT /api/presets/quality and the MCP admin tools (ADR 0005 §2, §5.3). The tools do not call
// the routes; both call these.

// errConfirmation is the API's answer to a change that needs confirm: true.
func errConfirmation(effect string) error {
	return badRequest("confirmation required: %s", effect)
}

// ChangeMode switches the mode. Switching to auto needs confirm; without it nothing changes
// and the result says what auto would do.
func (a *API) ChangeMode(ctx context.Context, target string, confirm bool) (settings.ModeResult, error) {
	if !slices.Contains(config.Modes, target) {
		return settings.ModeResult{}, badRequest("mode must be one of %s", strings.Join(config.Modes, ", "))
	}
	cur := a.Config(ctx).EffectiveMode()
	if target == config.ModeAuto && cur != config.ModeAuto && !confirm {
		pending, err := a.Store.CountPendingApprovals(ctx)
		if err != nil {
			return settings.ModeResult{}, err
		}
		return settings.ModeResult{Mode: cur, NeedsConfirm: true, Effect: fmt.Sprintf(
			"runs add releases to the download client without asking; %d picks are waiting in the queue", pending)}, nil
	}
	if err := a.Backend.SetMode(ctx, target); err != nil {
		return settings.ModeResult{}, err
	}
	return settings.ModeResult{Mode: target, Previous: cur}, nil
}

// PutMode is PUT /api/mode.
func (a *API) PutMode(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Mode    string `json:"mode"`
		Confirm bool   `json:"confirm"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	res, err := a.ChangeMode(r.Context(), in.Mode, in.Confirm)
	if err != nil {
		return err
	}
	if res.NeedsConfirm {
		return errConfirmation(res.Effect)
	}
	a.Log.Info("mode changed through the API", "mode", res.Mode, "by", route.Actor(r.Context()))
	route.WriteJSON(w, http.StatusOK, res)
	return nil
}

// ChangeDownloadPreset stores the preset and, when perDay is not nil, the per-day limit
// (0: none), then says what the library would look for.
func (a *API) ChangeDownloadPreset(ctx context.Context, preset string, perDay *int) (settings.DownloadPresetResult, error) {
	var out settings.DownloadPresetResult
	if preset == "" || preset == gates.DownloadCustom {
		return out, badRequest("preset: want one of %s", strings.Join(gates.DownloadPresets, ", "))
	}
	pd := ""
	if perDay != nil {
		pd = strconv.Itoa(*perDay)
	}
	if err := a.Backend.ApplyDownloads(ctx, preset, pd); err != nil {
		return out, err
	}
	cfg, _, err := a.globalGates(ctx)
	if err != nil {
		return out, err
	}
	out.Preset = gates.DownloadPresetOf(cfg)
	if cfg.RunCaps.Enabled {
		out.PerDay = cfg.RunCaps.PerDay
	}
	if out.Looking.Episodes, out.Looking.Series, err = a.Backend.CountFor(ctx, cfg); err != nil {
		return out, err
	}
	return out, nil
}

// PutDownloadPreset is PUT /api/presets/download.
func (a *API) PutDownloadPreset(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Preset string `json:"preset"`
		PerDay *int   `json:"per_day"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	res, err := a.ChangeDownloadPreset(r.Context(), in.Preset, in.PerDay)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, res)
	return nil
}

// PutQualityPreset is PUT /api/presets/quality.
func (a *API) PutQualityPreset(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Preset  string `json:"preset"`
		Confirm bool   `json:"confirm"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	p := rules.Preset(in.Preset)
	needs, err := a.Backend.ApplyQualityPreset(r.Context(), p, in.Confirm)
	if err != nil {
		return err
	}
	if needs {
		return errConfirmation(settings.QualityConfirmEffect(p))
	}
	route.WriteJSON(w, http.StatusOK, map[string]string{"preset": in.Preset})
	return nil
}
