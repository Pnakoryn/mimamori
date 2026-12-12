// SPDX-License-Identifier: GPL-3.0-or-later

package settings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// The writes of the settings page, the API and the MCP tools: the runtime settings, the
// group priority and a series' download choice. The pipeline reads them at the start of
// every run, so a change applies to the next run.

// InvalidError is a write the caller can correct (a bad value); nothing was written.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(format string, a ...any) error {
	return &InvalidError{Msg: fmt.Sprintf(format, a...)}
}

// SettingReader is what LoadRanking needs; *store.Store and *store.Tx satisfy it.
type SettingReader interface {
	GetSettingJSON(ctx context.Context, key string, v any) error
}

// LoadRanking reads the stored ranking, the defaults for the resolution preference when
// there is none.
func LoadRanking(ctx context.Context, st SettingReader, resolutions []string) (rules.Ranking, error) {
	var rk rules.Ranking
	switch err := st.GetSettingJSON(ctx, rules.SettingRanking, &rk); {
	case errors.Is(err, store.ErrNotFound):
		rk = rules.DefaultRanking(resolutions)
	case err != nil:
		return rk, err
	}
	return rk, nil
}

// RankingCutoffProblem says why saving rk would leave the upgrade cutoff of cfg without its
// resolution ("" when it does not, or when no cutoff is set). The message tells to change
// the cutoff first.
func RankingCutoffProblem(cfg *config.Config, rk rules.Ranking) string {
	p := cfg.CutoffProblem(rk.Resolutions)
	if p == "" {
		return ""
	}
	return p + "; change the cutoff first (Upgrades, on the Quality page)"
}

// Writer writes the runtime settings.
type Writer struct {
	Store *store.Store
	// Base is the configuration file; its resolution preference gives the default ranking.
	Base *config.Config
	// Effective returns the configuration the next run uses.
	Effective func(ctx context.Context) *config.Config
}

// Update is a change of the runtime settings; nil fields stay as they are.
type Update struct {
	WantedPolicy *string
	WantedGrace  *string
	Ranking      *rules.Ranking
}

// Update validates u and stores it in one transaction.
func (w *Writer) Update(ctx context.Context, u Update) error {
	var preset gates.Patch
	if u.WantedPolicy != nil {
		if !wanted.Policy(*u.WantedPolicy).Valid() {
			return invalid("wanted_policy: %q is not %q or %q", *u.WantedPolicy, wanted.AllMissing, wanted.AfterProgress)
		}
		preset, _ = gates.PresetPatch(*u.WantedPolicy)
	}
	if u.WantedGrace != nil {
		if d, err := time.ParseDuration(*u.WantedGrace); err != nil || d < 0 {
			return invalid("wanted_grace: %q is not a duration such as \"48h\"", *u.WantedGrace)
		}
	}
	if u.Ranking != nil {
		if err := u.Ranking.Validate(); err != nil {
			return invalid("%v", err)
		}
		if p := RankingCutoffProblem(w.Effective(ctx), *u.Ranking); p != "" {
			return invalid("ranking: %s", p)
		}
	}
	st := w.Store
	var nextGates gates.Patch
	if preset != nil {
		// The preset is a shortcut for the global list-progress gate.
		cur, err := wanted.GlobalPatch(ctx, st)
		if err != nil {
			return err
		}
		nextGates = gates.Merge(cur, preset)
		if _, err := w.Effective(ctx).Gates.Apply(nextGates); err != nil {
			return invalid("%v", err)
		}
	}
	return st.WithTx(ctx, func(tx *store.Tx) error {
		if preset != nil {
			if err := tx.SetSettingJSON(ctx, wanted.SettingGates, nextGates); err != nil {
				return err
			}
		}
		if u.WantedGrace != nil {
			if err := tx.SetSettingJSON(ctx, wanted.SettingGrace, *u.WantedGrace); err != nil {
				return err
			}
		}
		if u.Ranking != nil {
			rk := *u.Ranking
			if rk.Media == nil {
				// A client that does not know the preferences leaves them as they are.
				cur, err := LoadRanking(ctx, tx, w.Base.Preferences.Resolution)
				if err != nil {
					return err
				}
				rk.Media = cur.Media
			}
			return tx.SetSettingJSON(ctx, rules.SettingRanking, rk)
		}
		return nil
	})
}

// SetGroups replaces the global group priority list (seriesID 0) or the override of a
// series.
func (w *Writer) SetGroups(ctx context.Context, seriesID int64, groups []string) error {
	if seriesID < 0 {
		return invalid("series_id must be 0 (the global list) or a series ID")
	}
	for _, g := range groups {
		if strings.TrimSpace(g) == "" {
			return invalid("groups: empty group name")
		}
	}
	if seriesID != 0 {
		if _, err := w.Store.GetSeries(ctx, seriesID); err != nil {
			return fmt.Errorf("series %d: %w", seriesID, err)
		}
	}
	return w.Store.WithTx(ctx, func(tx *store.Tx) error {
		return tx.ReplaceGroupPriority(ctx, seriesID, groups)
	})
}

// SaveGlobalGates validates the global gate overrides p over the configuration and stores
// them (nil removes them).
func (w *Writer) SaveGlobalGates(ctx context.Context, p gates.Patch) error {
	if _, err := w.Effective(ctx).Gates.Apply(p); err != nil {
		return invalid("%v", err)
	}
	if p == nil {
		if err := w.Store.DeleteSetting(ctx, wanted.SettingGates); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}
	return w.Store.SetSettingJSON(ctx, wanted.SettingGates, p)
}

// globalGates is the global gate configuration: the effective one with the stored overrides.
func (w *Writer) globalGates(ctx context.Context) (gates.Config, error) {
	if _, err := wanted.GlobalPatch(ctx, w.Store); err != nil {
		return gates.Config{}, err
	}
	return wanted.GlobalGates(ctx, w.Store, w.Effective(ctx).Gates)
}

// SeriesGates returns a series' gate configuration and its own stored overrides.
func (w *Writer) SeriesGates(ctx context.Context, id int64) (gates.Config, gates.Patch, error) {
	global, err := w.globalGates(ctx)
	if err != nil {
		return gates.Config{}, nil, err
	}
	all, err := w.Store.ListSeriesGates(ctx)
	if err != nil {
		return gates.Config{}, nil, err
	}
	p, err := gates.ParsePatch(all[id])
	if err != nil {
		return global, nil, err
	}
	cfg, err := global.Apply(p)
	return cfg, p, err
}

// SaveSeriesGates validates a series' overrides over the global configuration and stores
// them (nil clears them).
func (w *Writer) SaveSeriesGates(ctx context.Context, id int64, p gates.Patch) error {
	if err := gates.CheckSeries(p); err != nil {
		return invalid("%v", err)
	}
	global, err := w.globalGates(ctx)
	if err != nil {
		return err
	}
	if _, err := global.Apply(p); err != nil {
		return invalid("%v", err)
	}
	if p == nil {
		if err := w.Store.ClearSeriesGates(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}
	return w.Store.SetSeriesGates(ctx, id, p.JSON())
}

// SetSeriesChoice saves the simple "Download for this series" choice: it replaces the
// choice and leaves the series' other overrides.
func (w *Writer) SetSeriesChoice(ctx context.Context, id int64, choice string) error {
	p, err := gates.SeriesChoicePatch(choice)
	if err != nil {
		return invalid("%v", err)
	}
	_, own, err := w.SeriesGates(ctx, id)
	if err != nil {
		return err
	}
	return w.SaveSeriesGates(ctx, id, gates.Merge(own, p))
}
