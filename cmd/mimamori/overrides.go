// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Pnakoryn/mimamori/internal/recognition"
)

// withEditor parses the flags in fs, loads the config and opens the store. The caller runs
// fn with the editor; changes land in the database and the running service picks them up
// when it reloads.
func withEditor(fs *flag.FlagSet, configPath *string, args []string, fn func(ctx context.Context, ed *recognition.Editor) error) error {
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, _, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return fn(ctx, &recognition.Editor{Store: st})
}

const corpusUsage = "usage: mimamori corpus export [--out file]  [--config path]"

// cmdCorpus implements "corpus export": the user's aliases, pins and folder mappings as
// golden-corpus candidates. Nothing leaves the machine; the user reviews the JSON before
// committing any of it.
func cmdCorpus(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "export" {
		return errors.New(corpusUsage)
	}
	fs := flag.NewFlagSet("corpus export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	outPath := fs.String("out", "", "write the cases to this file instead of stdout")
	return withEditor(fs, configPath, args[1:], func(ctx context.Context, ed *recognition.Editor) error {
		if fs.NArg() != 0 {
			return errors.New(corpusUsage)
		}
		cases, err := recognition.ExportLearnedCases(ctx, ed.Store)
		if err != nil {
			return err
		}
		if cases == nil {
			cases = []recognition.LearnedCase{}
		}
		b, err := json.MarshalIndent(cases, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if *outPath == "" {
			_, err = stdout.Write(b)
			return err
		}
		if err := os.WriteFile(*outPath, b, 0o600); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%d cases written to %s; check them by hand before adding them to testdata/releases\n", len(cases), *outPath)
		return err
	})
}
