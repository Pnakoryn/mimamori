// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/settings"
)

// The pipeline reads rules, group priority and the settings at the start of every run, so
// a change here applies to the next run.

// settingsWriter writes the runtime settings.
func (s *Server) settingsWriter() *settings.Writer {
	return &settings.Writer{Store: s.o.Store, Base: s.o.Config, Effective: s.effective}
}

// effective is the configuration the next run uses: the stored settings. A broken stored
// value is logged and ignored.
func (s *Server) effective(ctx context.Context) *config.Config {
	c, err := settings.Effective(context.WithoutCancel(ctx), s.o.Store, s.o.Config)
	if err != nil {
		s.log.Warn("ignoring a stored setting", "err", err)
	}
	return c
}

// dryRun reports whether runs are dry runs right now.
func (s *Server) dryRun(ctx context.Context) bool { return s.effective(ctx).DryRun() }
