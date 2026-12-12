// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Pnakoryn/mimamori/internal/backup"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/version"
)

// backupOptions builds the backup options of the configuration.
func backupOptions(cfg *config.Config, dir string, includeSecrets bool, kind string) backup.Options {
	if dir == "" {
		dir = cfg.Backup.Dir
	}
	return backup.Options{DataDir: cfg.DataDir, ConfigPath: cfg.Path, SecretFiles: cfg.SecretFiles(),
		Dir: dir, IncludeSecrets: includeSecrets, Kind: kind, AppVersion: version.Version}
}

// cmdBackup implements "backup": a snapshot while the service runs.
func cmdBackup(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	to := fs.String("to", "", "directory receiving the backup (default: [backup] dir, else data_dir/backups)")
	secrets := fs.Bool("include-secrets", false, "also copy secret.key and the *_file secrets (the backup then holds credentials)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: mimamori backup [--to DIR] [--include-secrets] [--config path]")
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := backup.Create(ctx, backupOptions(cfg, *to, *secrets, backup.KindManual))
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "backup %s (app %s, schema v%d)\n", res.Path, res.Meta.AppVersion, res.Meta.SchemaVersion)
	for _, w := range res.Warnings {
		_, _ = fmt.Fprintln(stdout, "warning:", w)
	}
	if res.Meta.IncludesSecrets {
		_, _ = fmt.Fprintln(stdout, "this backup holds your credentials (secret.key); keep it as private as the config")
	}
	return nil
}

// cmdRestore implements "restore DIR": the service must be stopped.
func cmdRestore(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	force := fs.Bool("force", false, "restore although the database has a leftover write-ahead log (the service crashed)")
	withConfig := fs.Bool("with-config", false, "also replace the config file with the one in the backup")
	usage := errors.New("usage: mimamori restore DIR [--force] [--with-config] [--config path]")
	// The directory may come before or after the flags.
	var dir string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		if dir != "" {
			return usage
		}
		dir, rest = fs.Arg(0), fs.Args()[1:]
	}
	if dir == "" {
		return usage
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := backup.Restore(ctx, backup.RestoreOptions{Backup: dir, DataDir: cfg.DataDir,
		ConfigPath: cfg.Path, WithConfig: *withConfig, Listen: cfg.Listen, Force: *force,
		SafetyDir: cfg.Backup.Dir, AppVersion: version.Version})
	if res != nil {
		if res.Safety != "" {
			_, _ = fmt.Fprintln(stdout, "the previous state was kept in", res.Safety)
		}
		for _, w := range res.Warnings {
			_, _ = fmt.Fprintln(stdout, "warning:", w)
		}
	}
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "restored %s (app %s, schema v%d, taken %s); start the service\n", dir,
		res.Meta.AppVersion, res.Meta.SchemaVersion, res.Meta.Created.Format(time.RFC3339))
	return nil
}

// scheduledBackups runs the [backup] schedule of serve until ctx ends.
func scheduledBackups(cfg *config.Config, logger *slog.Logger) *backup.Scheduler {
	if !cfg.Backup.Enabled {
		return nil
	}
	return &backup.Scheduler{Options: backupOptions(cfg, "", cfg.Backup.IncludeSecrets, backup.KindScheduled),
		Interval: cfg.Backup.Interval.Std(), Keep: cfg.Backup.Keep, Log: logger}
}
