// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/client/qbittorrent"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/mediaserver"
	"github.com/Pnakoryn/mimamori/internal/notify"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/relations"
	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/setup"
	"github.com/Pnakoryn/mimamori/internal/source"
	"github.com/Pnakoryn/mimamori/internal/source/animetosho"
	"github.com/Pnakoryn/mimamori/internal/source/nyaa"
	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/version"
	"github.com/Pnakoryn/mimamori/internal/web"
)

// notifyDrain is how long a command waits for queued notifications before it exits.
const notifyDrain = 10 * time.Second

// clock is the time source of the pipeline commands (tests fix it).
var clock = time.Now

// anilistURL is the AniList GraphQL endpoint (tests point it at a fake).
var anilistURL = anilist.Endpoint

// relationsURL is where the anime-relations file is fetched from (tests override it).
var relationsURL = relations.DefaultURL

// subspleaseURL is the base of the default SubsPlease source (tests point it at a fake);
// subspleaseInterval its request spacing (zero: the source's default; tests shorten it).
// qbitStopPoll the qBittorrent client's poll after a stopped add (zero: its default).
var (
	subspleaseURL      = subsplease.DefaultBase
	subspleaseInterval time.Duration
	qbitStopPoll       time.Duration
)

// Test hooks of serve: apiRunner wraps the runner the API starts runs and plan previews with
// (to inject a regression), listening learns the API's address, scheduling sees the
// scheduler before it starts (to learn when its startup jobs are done).
var (
	apiRunner  = func(r web.Runner) web.Runner { return r }
	listening  = func(net.Addr) {}
	scheduling = func(*orchestrator.Scheduler) {}
)

// newPipeline wires the pipeline (the list, the sources and the download client from the
// configuration) and returns it with the download client. Nothing is contacted here.
//
// Credentials are read through providers, never copied at startup: the qBittorrent client
// and the notification channels are rebuilt at the start of a run when their settings
// changed in the web UI, and the AniList adapter asks for the token on every request. So a
// change applies to the next run without a restart (docs/DESIGN.md, "Secrets").
func newPipeline(cfg *config.Config, st *store.Store, v *secrets.Vault, log *slog.Logger) (*orchestrator.Orchestrator, client.DownloadClient, *listsync.Syncer, error) {
	// A stored integration that cannot be used is left off, not a reason to stop the start;
	// the bootstrap file was checked by openStore. The doctor reports the same (settings.WithoutInvalid).
	cfg, bad := settings.WithoutInvalid(cfg)
	for _, k := range settings.SortedKeys(bad) {
		log.Warn("the stored setting is not usable; "+settings.OffNote(k)+" until it is set again with `mimamori settings set "+k+"` or on its Settings page",
			"setting", k, "err", bad[k])
	}
	src, err := nyaa.New(nyaa.Options{BaseURL: cfg.Nyaa.BaseURL, MinInterval: cfg.Nyaa.MinInterval.Std(), Store: st})
	if err != nil {
		return nil, nil, nil, err
	}
	var fallback source.Source
	if cfg.AnimeTosho.Enabled {
		at, err := animetosho.New(animetosho.Options{BaseURL: cfg.AnimeTosho.BaseURL,
			MinInterval: cfg.AnimeTosho.MinInterval.Std(), Store: st})
		if err != nil {
			return nil, nil, nil, err
		}
		fallback = at
	}
	extra, err := adapters.BuildConfigured(cfg, adapters.Builtin().Sources, provider.Deps{Store: st, Log: log,
		Secrets: func(ctx context.Context, name string) (string, error) { return secrets.Value(ctx, v, cfg, name) }})
	if err != nil {
		return nil, nil, nil, err
	}
	// A fresh install (no [[sources]] configured) gets SubsPlease as the default airing source,
	// asked first in the feeds stage; nyaa stays the fallback for everything SubsPlease cannot
	// serve (backfill, other groups, dubs, text queries) — docs/adr/0006-simple-to-run.md §7. An install
	// that configured sources keeps exactly those.
	if len(cfg.Sources) == 0 {
		sp, err := subsplease.New(subsplease.Options{Store: st, BaseURL: subspleaseURL, MinInterval: subspleaseInterval})
		if err != nil {
			return nil, nil, nil, err
		}
		extra.Airing = append([]source.Source{sp}, extra.Airing...)
	}
	qb, err := newClient(cfg, st, v, log)
	if err != nil {
		return nil, nil, nil, err
	}
	rel := relations.NewManager(st)
	rel.URL = relationsURL
	list, err := newList(cfg, st, v, log, rel)
	if err != nil {
		return nil, nil, nil, err
	}
	servers, err := newMediaServers(cfg, st, v, log)
	if err != nil {
		return nil, nil, nil, err
	}
	channels := func(ctx context.Context) (config.Notify, error) {
		filled, err := secrets.Fill(ctx, v, cfg)
		return filled.Notify, err // what can be read is used; the error names what cannot
	}
	return orchestrator.New(cfg, orchestrator.Deps{
		Store: st, List: list, Source: src, Fallback: fallback, Airing: extra.Airing, Indexers: extra.Indexers, Client: qb, Relations: rel, Log: log, Now: clock,
		MediaServers: servers,
		Notify:       notify.NewLive(channels, st, log),
		TokenExpiry:  tokenExpiryOf(list),
		AddLibrary: func(ctx context.Context, id int64) (bool, string, error) {
			res, err := (&follow.Service{Store: st, Lists: list}).AddLibrary(ctx, id) // the service the web server uses
			if err != nil {
				return false, "", err
			}
			return res.Added, res.SeriesTitle, nil
		},
		FetchMedia: anilist.New(anilist.Options{URL: anilistURL}).MediaByIDs, // the first list is AniList; public data needs no token
	}), qb, list, nil
}

// newClient builds the download client: the `[client]` instance through its adapter, else
// qBittorrent from the [qbittorrent] section, whose URL and user name the web UI may change.
func newClient(cfg *config.Config, st *store.Store, v *secrets.Vault, log *slog.Logger) (client.DownloadClient, error) {
	reg := adapters.Builtin()
	inst, ok, err := adapters.ConfiguredClientChecked(cfg, reg.Clients)
	if err != nil {
		return nil, err
	}
	if ok {
		return reg.Clients.Build(inst, provider.Deps{Store: st, Log: log, DataDir: cfg.DataDir,
			Secrets: func(ctx context.Context, name string) (string, error) { return secrets.Value(ctx, v, cfg, name) }})
	}
	live := qbittorrent.NewLive(cfg.QBittorrent, nil, func(ctx context.Context) (qbittorrent.Conn, error) {
		eff, err := settings.Effective(ctx, st, cfg) // URL and user name may be changed in the web UI
		if err != nil {
			log.Warn("ignoring a stored setting", "err", err)
		}
		pass, err := secrets.Value(ctx, v, cfg, "qbittorrent.password")
		return qbittorrent.Conn{URL: eff.QBittorrent.URL, Username: eff.QBittorrent.Username, Password: config.Secret(pass)}, err
	})
	live.StopPoll = qbitStopPoll
	return live, nil
}

// closeClient stops a download client that runs in this process (client.Service).
func closeClient(dl client.DownloadClient, log *slog.Logger) {
	if svc, ok := dl.(client.Service); ok {
		if err := svc.Close(); err != nil {
			log.Warn("stopping the built-in torrent client", "err", err)
		}
	}
}

// newMediaServers builds the `[[media_servers]]` instances: the servers to refresh after
// downloads complete.
func newMediaServers(cfg *config.Config, st *store.Store, v *secrets.Vault, log *slog.Logger) ([]mediaserver.Server, error) {
	reg := adapters.Builtin().MediaServers
	insts, err := adapters.ConfiguredMediaServers(cfg, reg)
	if err != nil {
		return nil, err
	}
	deps := provider.Deps{Store: st, Log: log,
		Secrets: func(ctx context.Context, name string) (string, error) { return secrets.Value(ctx, v, cfg, name) }}
	var servers []mediaserver.Server
	for _, inst := range insts {
		s, err := reg.Build(inst, deps)
		if err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}
	return servers, nil
}

// cmdServe implements "serve": the scheduler runs the pipeline until SIGINT/SIGTERM.
func cmdServe(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	level := fs.String("log-level", "info", "log level: debug, info, warn, error")
	configPath := addConfigFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := noStrayArgs(fs, "usage: mimamori serve [--config path] [--log-level level]"); err != nil {
		return err
	}
	logger, err := newLogger(stderr, *level)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rs := newRestarter(cancel, logger)
	stored := func() (string, error) { return storedListen(fs, *configPath) }
	err = serveWith(ctx, cfg, logger, stdout, web.Options{Restart: rs.Restart, StoredListen: stored})
	rs.after(err)
	return err
}

// warnCutoff logs a warning when the stored upgrade cutoff is not a resolution of the
// effective ranking, so upgrades never reach it. The config load cannot check this (the
// ranking is in the database), so it is checked here and on every save.
func warnCutoff(ctx context.Context, st *store.Store, cfg *config.Config, logger *slog.Logger) {
	eff, _ := settings.Effective(ctx, st, cfg)
	if eff == nil {
		return
	}
	rk, err := settings.LoadRanking(ctx, st, eff.Preferences.Resolution)
	if err != nil {
		return
	}
	if p := eff.CutoffProblem(rk.Resolutions); p != "" {
		logger.Warn("the stored upgrade cutoff is not a preferred resolution, so upgrades never reach it; change it in the settings", "problem", p)
	}
}

// serve runs the scheduler until ctx ends and returns once the run in progress stopped. The
// setup code, if one is needed, is also printed on stdout.
func serve(ctx context.Context, cfg *config.Config, logger *slog.Logger, stdout io.Writer) error {
	return serveWith(ctx, cfg, logger, stdout, web.Options{})
}

// serveWith is serve with extra web options (Restart, StoredListen).
func serveWith(ctx context.Context, cfg *config.Config, logger *slog.Logger, stdout io.Writer, extra web.Options) error {
	if err := cfg.EnsureDataDir(); err != nil {
		return fmt.Errorf("create data folder: %w", err)
	}
	logger.Info(fmt.Sprintf("data folder %s (%s)", cfg.DataDir, cfg.DataDirRule))
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	if _, ok, err := settings.Imported(ctx, st); err == nil && ok {
		if w := settings.IgnoredWarning(cfg.Loaded(), cfg); w != "" {
			logger.Warn(w)
		}
	}
	logger.Info("starting", "version", version.Version, "commit", version.Commit,
		"listen", cfg.Listen, "mode", cfg.EffectiveMode())
	clientName := adapters.Builtin().ClientName(adapters.ConfiguredClient(cfg))
	switch cfg.EffectiveMode() {
	case config.ModeDryRun:
		logger.Warn("dry_run is on: releases are planned and logged, nothing is added to the download client (" + clientName + ")")
	case config.ModeApprove:
		logger.Info("approve mode: picks are queued and added to the download client (" + clientName + ") only after you approve them")
	case config.ModeAuto:
		logger.Info("auto mode: picks are added to the download client (" + clientName + ") without asking")
	}
	seeded, err := rules.Seed(ctx, st, cfg.Preferences)
	if err != nil {
		return err
	}
	if seeded {
		logger.Info("seeded default rules and group priority from [preferences]")
	}
	if _, err := rules.Load(ctx, st, cfg.Preferences); err != nil {
		return err // an invalid stored rule: fail at startup, not on the first run
	}
	vault, err := openVault(cfg, st)
	if err != nil {
		return err
	}
	orc, dl, list, err := newPipeline(cfg, st, vault, logger)
	if err != nil {
		return err
	}
	defer orc.Close(notifyDrain)
	if svc, ok := dl.(client.Service); ok {
		// The built-in client runs in this process: start it now so that its torrents resume
		// at once, and stop it (cleanly, so no verify is needed) after the API and scheduler.
		defer closeClient(dl, logger)
		if err := svc.Start(ctx); err != nil {
			logger.Error("the built-in torrent client did not start; it is tried again when it is next used", "err", err)
		}
	}
	warnCutoff(ctx, st, cfg, logger)
	sch := orchestrator.NewScheduler(orc, st, orchestrator.ScheduleFrom(cfg), logger)
	// Intervals edited in the web UI apply without a restart.
	sch.Tune = func(ctx context.Context) orchestrator.Schedule {
		eff, _ := settings.Effective(ctx, st, cfg) // a broken stored value is skipped
		return orchestrator.ScheduleFrom(eff)
	}
	check := &setup.Checker{Config: cfg, Store: st, Secrets: vault, Now: clock}
	// Nothing is scheduled until the instance is set up (docs/adr/0004-ui-tiers.md §5).
	sch.Ready = check.Ready
	scheduling(sch)
	opts := web.Options{Config: cfg, Store: st, Secrets: vault, Syncer: list, Runner: apiRunner(orc), Manual: orc.Manual(), Client: dl, Next: sch.Next, Log: logger,
		Stalled: func() bool {
			_, stalled := sch.Stalled(time.Now()) // the scheduler's clock, not the fixable clock
			return stalled
		},
		Stdout: stdout, Now: clock, Version: version.Version, Dev: devBuild, AniListURL: anilistURL,
		Restart: extra.Restart, StoredListen: extra.StoredListen}
	// The demo instance of `make dev` (dev build only; false in every other build).
	demo, err := devDemo(ctx, cfg, st, logger, &opts)
	if err != nil {
		return err
	}
	api := web.New(opts)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	listening(ln.Addr())

	// The API and the scheduler end together: a failure of either stops the other.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	apiErr := make(chan error, 1)
	go func() {
		err := api.ServeListener(ctx, ln)
		cancel()
		apiErr <- err
	}()
	if bs := scheduledBackups(cfg, logger); bs != nil {
		logger.Info("scheduled backups are on", "every", cfg.Backup.Interval.String(), "keep", cfg.Backup.Keep)
		bs.OnResult = func(ctx context.Context, err error) {
			orc.Notifier().Problem(ctx, "backup", "the scheduled backup", err)
		}
		go bs.Run(ctx)
	}
	wd := newWatchdog(sch.Stalled, logger)
	go wd.run(ctx, cancel)
	var schErr error
	if demo {
		<-ctx.Done() // no scheduled job: each one would ask a service the demo does not have
	} else {
		schErr = sch.Run(ctx)
	}
	cancel()
	err = <-apiErr
	if wd.fired.Load() {
		return errStalled // also when the job did stop: the supervisor restarts only on a failure
	}
	if err != nil {
		return err
	}
	if schErr != nil && !errors.Is(schErr, context.Canceled) {
		return schErr
	}
	logger.Info("shut down")
	return nil
}
