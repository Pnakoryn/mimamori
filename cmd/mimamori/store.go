// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// bootstrapProblem is the first problem of the adapter instances the config file sets, nil
// when there is none. An invalid bootstrap file stops the start and `config check`; only a
// stored setting is left off (newPipeline).
func bootstrapProblem(cfg *config.Config) error {
	if bad := settings.IntegrationProblems(cfg.Loaded()); len(bad) > 0 {
		k := settings.SortedKeys(bad)[0]
		return fmt.Errorf("config file: %s: %w", k, bad[k])
	}
	return nil
}

// openStore opens the database of cfg (a configuration as loadConfig read it). The first
// open imports the settings the configuration sets (docs/adr/0006-simple-to-run.md §4); the
// configuration returned has the stored settings in force instead of the file's.
func openStore(ctx context.Context, cfg *config.Config) (*store.Store, *config.Config, error) {
	if err := bootstrapProblem(cfg); err != nil {
		return nil, nil, err
	}
	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return nil, nil, err
	}
	eff, err := settings.Prepare(ctx, st, cfg.Loaded(), slog.Default(), clock())
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	return st, eff, nil
}
