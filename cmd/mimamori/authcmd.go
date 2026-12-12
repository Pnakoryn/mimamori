// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web"
)

const userUsage = "usage: mimamori user set-password [--password-stdin]  [--config path]"

// withStore parses the flags in fs, loads the config and opens the store for fn.
func withStore(fs *flag.FlagSet, configPath *string, args []string, fn func(ctx context.Context, cfg *config.Config, st *store.Store) error) error {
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
	return fn(ctx, cfg, st)
}

// cmdUser implements "user set-password": the bcrypt hash of the admin password goes into
// the database. Existing sessions end, and so does the setup code: its file in data_dir is
// removed once the hash is stored (ADR 0006 §2).
func cmdUser(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "set-password" {
		return errors.New(userUsage)
	}
	fs := flag.NewFlagSet("user set-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	fromStdin := fs.Bool("password-stdin", false, "read the password from standard input (one line) instead of prompting")
	return withStore(fs, configPath, args[1:], func(ctx context.Context, cfg *config.Config, st *store.Store) error {
		pw, err := readPassword(stdin, stderr, *fromStdin)
		if err != nil {
			return err
		}
		hash, err := web.HashPassword(pw)
		if err != nil {
			return err
		}
		if err := st.SetAdminPasswordHash(ctx, hash, time.Now()); err != nil {
			return err
		}
		// The password is set: failing to remove the code file is only a warning.
		file := filepath.Join(cfg.DataDir, web.SetupCodeFile)
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			_, _ = fmt.Fprintf(stderr, "warning: cannot remove %s: %v\n", file, err)
		}
		_, err = fmt.Fprintln(stdout, "admin password set; existing sessions ended")
		return err
	})
}

// readPassword prompts twice on a terminal, otherwise (or with --password-stdin) reads one line.
func readPassword(stdin io.Reader, stderr io.Writer, fromStdin bool) (string, error) {
	if f, ok := stdin.(*os.File); ok && !fromStdin && term.IsTerminal(int(f.Fd())) {
		read := func(prompt string) (string, error) {
			_, _ = fmt.Fprint(stderr, prompt)
			b, err := term.ReadPassword(int(f.Fd()))
			_, _ = fmt.Fprintln(stderr)
			return string(b), err
		}
		a, err := read("New admin password: ")
		if err != nil {
			return "", err
		}
		b, err := read("Repeat: ")
		if err != nil {
			return "", err
		}
		if a != b {
			return "", errors.New("the passwords differ")
		}
		return a, nil
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no password on standard input")
	}
	return strings.TrimRight(line, "\r\n"), nil
}
