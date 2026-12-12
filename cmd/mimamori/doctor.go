// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Pnakoryn/mimamori/internal/doctor"
)

// cmdDoctor implements "doctor": check the whole setup and print how to fix what is
// wrong. It exits non-zero when a check fails.
func cmdDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	asJSON := fs.Bool("json", false, "print the report as JSON (the structure of GET /api/doctor)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: mimamori doctor [--config path] [--json]")
	}
	cfg, cfgErr := loadConfig(fs, *configPath)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rep := doctor.Run(ctx, doctor.Options{Config: cfg, ConfigErr: cfgErr, AniListURL: anilistURL})
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep.Body()); err != nil {
			return err
		}
	} else {
		rep.Write(stdout)
	}
	if rep.Failed() {
		return errors.New("doctor found problems")
	}
	return nil
}
