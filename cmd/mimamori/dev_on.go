// SPDX-License-Identifier: GPL-3.0-or-later

//go:build dev

package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/demo"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web"
)

// devBuild is true in a binary built with `-tags dev` (`make dev`): the server then routes the
// pages that exist for development only (/styleguide).
const devBuild = true

// demoEnv is the variable `make dev` sets: with it, serve seeds the demo data into a database
// that has no series.
const demoEnv = "MIMAMORI_DEV_DEMO"

// devDemo turns the instance into the demo of `make dev` and reports whether it is one: a
// database the demo data was seeded into (now, when demoEnv is set and it has no series, or
// by an earlier start). A demo instance talks to no outside service: every HTTP request of
// the process is refused (demo.Offline), the web UI gets the demo's download client and setup
// check instead of the real ones, and the caller runs no scheduled job.
func devDemo(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger, o *web.Options) (bool, error) {
	now := clock()
	if os.Getenv(demoEnv) != "" {
		seeded, err := demo.Seed(ctx, st, o.Secrets, cfg, now)
		if err != nil {
			return false, err
		}
		if seeded {
			log.Info("seeded the demo data", "library", cfg.LibraryRoot)
		}
	}
	at, ok, err := demo.SeededAt(ctx, st)
	if err != nil || !ok {
		return false, err
	}
	if !demo.WeekStart(at).Equal(demo.WeekStart(now)) {
		log.Warn("the demo data is from an earlier week, so this week's calendar is empty: run `make dev-reset`, then `make dev`",
			"seeded", at.Format(time.DateOnly))
	}
	http.DefaultTransport = demo.Offline{}
	o.Client, o.Doctor, o.QBitTest = demo.Client{}, demo.Doctor, demo.Doctor
	o.Next = func() map[orchestrator.Kind]time.Time {
		return map[orchestrator.Kind]time.Time{orchestrator.KindFeeds: now.Add(15 * time.Minute),
			orchestrator.KindSync: now.Add(time.Hour), orchestrator.KindBackfill: now.Add(6 * time.Hour)}
	}
	log.Info("demo instance: no scheduled job runs and no request leaves this process")
	return true, nil
}
