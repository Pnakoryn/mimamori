// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The download gates (internal/gates, docs/DESIGN.md §4.2.8). The config file's [gates]
// section is the baseline; the global overrides are a merge patch stored under
// wanted.SettingGates, a series' own overrides a merge patch in series_gates. Every run reads
// them again, so a change applies to the next run.

// GatesBody is the global gate configuration as the API shows it.
type GatesBody struct {
	// Gates is the configuration in force: the config file with the overrides laid over it.
	Gates gates.Config `json:"gates"`
	// Overrides are the stored overrides ({} when the config file's values apply).
	Overrides gates.Patch `json:"overrides"`
	// Chain is the order the episode gates run in.
	Chain []gates.Name `json:"chain"`
	// Preset names the wanted policy (gates preset) the list-progress gate corresponds to.
	Preset string `json:"preset"`
}

func newGatesBody(cfg gates.Config, p gates.Patch) GatesBody {
	if p == nil {
		p = gates.Patch{}
	}
	return GatesBody{Gates: cfg, Overrides: p, Chain: cfg.Chain(), Preset: gates.PresetOf(cfg)}
}

// decodePatch reads a JSON merge patch from the body; null and {} are both "no change"
// to merge, reported by null = true for null.
func decodePatch(r *http.Request) (p gates.Patch, null bool, err error) {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, route.MaxBody))
	if err != nil {
		return nil, false, badRequest("reading the body: %v", err)
	}
	return ParsePatchJSON(b)
}

// ParsePatchJSON reads a merge patch; null is reported by null = true.
func ParsePatchJSON(b []byte) (gates.Patch, bool, error) {
	if string(bytes.TrimSpace(b)) == "null" {
		return nil, true, nil
	}
	p, err := gates.ParsePatch(b)
	if err != nil {
		return nil, false, badRequest("%v", err)
	}
	return p, false, nil
}

// GetGates is GET /api/gates.
func (a *API) GetGates(w http.ResponseWriter, r *http.Request) error {
	cfg, p, err := a.globalGates(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, newGatesBody(cfg, p))
	return nil
}

// PutGates merges a JSON merge patch into the stored global overrides: {"look_ahead":
// {"enabled": true, "max": 2}} changes those fields, a null goes back to the config file's
// value, and a body of null drops every override.
func (a *API) PutGates(w http.ResponseWriter, r *http.Request) error {
	change, null, err := decodePatch(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var next gates.Patch
	if !null {
		cur, err := wanted.GlobalPatch(ctx, a.Store)
		if err != nil {
			return err
		}
		// A change that names an unknown gate or field is an error, even where merging
		// would drop it.
		if _, err := a.Config(ctx).Gates.Apply(change); err != nil {
			return badRequest("%v", err)
		}
		next = gates.Merge(cur, change)
	}
	if err := a.saveGlobalGates(ctx, next); err != nil {
		return err
	}
	return a.GetGates(w, r)
}

// DeleteGates is DELETE /api/gates: every override goes.
func (a *API) DeleteGates(w http.ResponseWriter, r *http.Request) error {
	if err := a.saveGlobalGates(r.Context(), nil); err != nil {
		return err
	}
	return a.GetGates(w, r)
}

// GlobalGates returns the global gate configuration, the stored overrides laid over base
// (the config file's gates), and the overrides.
func GlobalGates(ctx context.Context, st *store.Store, base gates.Config) (gates.Config, gates.Patch, error) {
	p, err := wanted.GlobalPatch(ctx, st)
	if err != nil {
		return gates.Config{}, nil, err
	}
	cfg, err := wanted.GlobalGates(ctx, st, base)
	return cfg, p, err
}

func (a *API) globalGates(ctx context.Context) (gates.Config, gates.Patch, error) {
	return GlobalGates(ctx, a.Store, a.Config(ctx).Gates)
}

// saveGlobalGates validates the overrides p over the config file and stores them (nil
// removes them).
func (a *API) saveGlobalGates(ctx context.Context, p gates.Patch) error {
	return DomainErr(a.settingsWriter().SaveGlobalGates(ctx, p))
}
