// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The download gates (internal/gates, docs/DESIGN.md §4.2.8). The config file's [gates]
// section is the baseline; the global overrides are a merge patch stored under
// wanted.SettingGates, a series' own overrides a merge patch in series_gates. Every run reads
// them again, so a change applies to the next run.

// calculator returns a wanted calculator using the gates of the current configuration.
func (s *Server) calculator(ctx context.Context) *wanted.Calculator {
	c := wanted.New(s.o.Store, nil)
	c.SetGates(s.effective(ctx).Gates)
	return c
}

// globalGates returns the global gate configuration and the stored overrides.
func (s *Server) globalGates(ctx context.Context) (gates.Config, gates.Patch, error) {
	return api.GlobalGates(ctx, s.o.Store, s.effective(ctx).Gates)
}

// saveGlobalGates validates the overrides p over the config file and stores them (nil
// removes them).
func (s *Server) saveGlobalGates(ctx context.Context, p gates.Patch) error {
	return api.DomainErr(s.settingsWriter().SaveGlobalGates(ctx, p))
}

// seriesGates returns a series' gate configuration and its own overrides.
func (s *Server) seriesGates(ctx context.Context, id int64) (gates.Config, gates.Patch, error) {
	return s.settingsWriter().SeriesGates(ctx, id)
}

// saveSeriesGates validates a series' overrides over the global configuration and stores
// them (nil clears them).
func (s *Server) saveSeriesGates(ctx context.Context, id int64, p gates.Patch) error {
	return api.DomainErr(s.settingsWriter().SaveSeriesGates(ctx, id, p))
}

// presetChange returns the merge patch that sets a series' list-progress gate to a preset
// ("" drops the series' own list-progress setting).
func presetChange(policy string) (gates.Patch, error) {
	if policy == "" {
		return gates.Patch{string(gates.ListProgress): nil}, nil
	}
	if !wanted.Policy(policy).Valid() {
		return nil, badRequest("policy: %q is not %q or %q", policy, wanted.AllMissing, wanted.AfterProgress)
	}
	p, err := gates.PresetPatch(policy)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	return p, nil
}
