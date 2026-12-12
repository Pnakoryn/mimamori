// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/recognition"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/settings"
)

// Manual returns the manual search and grab service of the series page, wired to the same
// sources, download client and configuration as the pipeline. It does not take the run
// lock: a search or grab may happen while a run is in progress.
func (o *Orchestrator) Manual() *manual.Service {
	var redirect recognition.Redirector
	if o.d.Relations != nil {
		redirect = o.d.Relations
	} else if t, err := relations.Embedded(); err == nil {
		redirect = t
	}
	return &manual.Service{
		Store: o.d.Store, Source: o.d.Source, Fallback: o.d.Fallback, Indexers: o.d.Indexers, Relations: redirect, Client: o.d.Client,
		Config: func(ctx context.Context) *config.Config {
			cfg, err := settings.Effective(context.WithoutCancel(ctx), o.d.Store, o.cfg)
			if err != nil {
				o.d.Log.Warn("ignoring a stored setting", "err", err)
			}
			return cfg
		},
		Log: o.d.Log, Now: o.d.Now,
	}
}
