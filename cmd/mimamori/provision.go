// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Pnakoryn/mimamori/internal/adapters"
	"github.com/Pnakoryn/mimamori/internal/anilist"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/oauth"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Headless provisioning (docs/DEPLOY.md, "Provisioning from a script"): the credentials and
// runtime settings of the web UI, from the command line. Secret values are read from
// standard input or a file, never from arguments, and are never printed: not in output,
// not in errors. Every command reports what it did ("set", "cleared", "unchanged"), and
// running it again changes nothing. The changes go through the same store as the UI, so a
// running service applies them without a restart.

const (
	//nolint:gosec // G101: usage text, not a credential
	secretsUsage = `usage: mimamori secrets status [--json]
       mimamori secrets set <key> (--stdin | --file PATH) [--if-missing] [--no-verify]
       mimamori secrets clear <key>
  all take [--config path]; the value is never taken from arguments`
	settingsUsage = `usage: mimamori settings get [<key>]
       mimamori settings set <key> <value> [--if-missing] [--allow-mode-change]
  all take [--config path]; mode needs --allow-mode-change`

	cliActor = "cli"
)

// parseInterleaved parses flags that may come before or after the positional arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// provisionContext ends on SIGINT/SIGTERM.
func provisionContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// cmdSecrets implements "secrets status|set|clear".
func cmdSecrets(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(secretsUsage)
	}
	sub := args[0]
	fs := flag.NewFlagSet("secrets "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	var (
		asJSON, fromStdin, ifMissing, noVerify *bool
		file                                   *string
	)
	switch sub {
	case "status":
		asJSON = fs.Bool("json", false, "print JSON")
	case "set":
		fromStdin = fs.Bool("stdin", false, "read the value from standard input")
		file = fs.String("file", "", "read the value from `PATH`")
		ifMissing = fs.Bool("if-missing", false, "leave a credential that is already set as it is")
		noVerify = fs.Bool("no-verify", false, "do not check an AniList token with AniList")
	case "clear":
	default:
		return errors.New(secretsUsage)
	}
	pos, err := parseInterleaved(fs, args[1:])
	if err != nil {
		return err
	}
	want := 0
	if sub != "status" {
		want = 1
	}
	if len(pos) != want {
		return errors.New(secretsUsage)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	ctx, stop := provisionContext()
	defer stop()

	switch sub {
	case "status":
		return secretsStatus(ctx, cfg, *asJSON, stdout)
	case "set":
		if *fromStdin == (*file != "") {
			return errors.New("give the value with exactly one of --stdin and --file PATH (never as an argument)")
		}
		return secretsSet(ctx, cfg, pos[0], stdin, *file, *ifMissing, !*noVerify, stdout)
	}
	return secretsClear(ctx, cfg, pos[0], stdout)
}

func hasKeyFile(cfg *config.Config) bool {
	_, err := os.Stat(secrets.KeyPath(cfg.DataDir))
	return !errors.Is(err, fs.ErrNotExist)
}

func secretsStatus(ctx context.Context, cfg *config.Config, asJSON bool, stdout io.Writer) error {
	var v *secrets.Vault
	if hasKeyFile(cfg) { // no key, nothing stored: do not create anything
		st, cfg, err := openStore(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		if v, err = secrets.Load(st, cfg.DataDir); err != nil {
			return err
		}
	}
	sts, err := secretCatalog(cfg).Statuses(ctx, v, cfg)
	if err != nil {
		return err
	}
	return printStatuses(sts, asJSON, stdout)
}

func printStatuses(sts []secrets.Status, asJSON bool, stdout io.Writer) error {
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(sts)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "KEY\tSTATE\tSOURCE\tUPDATED_AT\tBY")
	for _, s := range sts {
		state, src, at, by := "unset", "-", "-", "-"
		if s.Set {
			state, src = "set", s.Source
			if s.Ref != "" {
				src += " (" + s.Ref + ")"
			}
		}
		if s.Unreadable {
			state = "unreadable"
		}
		if s.UpdatedAt != nil {
			at, by = s.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"), s.UpdatedBy
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Key, state, src, at, by)
	}
	return tw.Flush()
}

// readSecretValue reads the value from a file or standard input.
func readSecretValue(stdin io.Reader, path string) (string, error) {
	r := stdin
	if path != "" {
		f, err := os.Open(path) //nolint:gosec // G304: path is the operator's --file flag
		if err != nil {
			return "", fmt.Errorf("read the value: %w", err)
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, secrets.MaxValue+1024))
	if err != nil {
		return "", errors.New("read the value: " + err.Error())
	}
	return string(b), nil
}

// secretCatalog is every credential this build manages: the built-in ones and those that the
// configured adapter instances declare (sources.<name>.api_key, ...).
func secretCatalog(cfg *config.Config) *secrets.Catalog {
	return secrets.NewCatalog(secrets.FieldsFor(adapters.Instances(cfg), adapters.Builtin().Describe))
}

func lookupSecret(cfg *config.Config, key string) (secrets.Field, error) {
	c := secretCatalog(cfg)
	f, ok := c.Lookup(key)
	if !ok {
		names := make([]string, 0, len(c.Fields()))
		for _, f := range c.Fields() {
			names = append(names, f.Key)
		}
		return f, fmt.Errorf("no credential named %q (known: %s)", key, strings.Join(names, ", "))
	}
	return f, nil
}

func secretsSet(ctx context.Context, cfg *config.Config, key string, stdin io.Reader, file string,
	ifMissing, verify bool, stdout io.Writer) error {
	f, err := lookupSecret(cfg, key)
	if err != nil {
		return err
	}
	if _, o := secrets.ConfigValue(cfg, key); o.Kind != "" && o.Kind != config.OriginStore {
		if val, _ := secrets.ConfigValue(cfg, key); val != "" {
			if ifMissing {
				_, err = fmt.Fprintf(stdout, "%s: unchanged (set by the configuration: %s)\n", key, o.Kind)
				return err
			}
			return fmt.Errorf("%s is set by the configuration (%s) and cannot be changed here", key, o.Kind)
		}
	}
	raw, err := readSecretValue(stdin, file)
	if err != nil {
		return err
	}
	value, err := secrets.Normalize(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if f.Kind == secrets.KindURL && config.CheckHTTPURL(value) != nil {
		return fmt.Errorf("%s: must be an http(s) URL with a host", key) // the URL is a secret
	}
	if f.Kind == secrets.KindOAuth {
		if _, err := oauth.Parse(value); err != nil {
			return fmt.Errorf("%s: want the access token or the token set as JSON", key)
		}
	}
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	v, err := secrets.Open(st, cfg.DataDir)
	if err != nil {
		return err
	}
	cur, err := v.Get(ctx, key)
	switch {
	case err == nil && (ifMissing || cur == value):
		_, err = fmt.Fprintf(stdout, "%s: unchanged\n", key)
		return err
	case err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, secrets.ErrUnreadable):
		return fmt.Errorf("%s: %w", key, err)
	}
	if key == anilist.SettingToken {
		if err := saveAniListToken(ctx, v, strings.TrimSpace(value), verify); err != nil {
			return err
		}
	} else if err := v.Set(ctx, key, value, cliActor); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	_, err = fmt.Fprintf(stdout, "%s: set\n", key)
	return err
}

// saveAniListToken checks the token with AniList, as the web UI does, and stores it with
// whose it is.
func saveAniListToken(ctx context.Context, v *secrets.Vault, token string, verify bool) error {
	if !verify {
		return anilist.SaveToken(ctx, v, token, cliActor)
	}
	user, err := anilist.New(anilist.Options{URL: anilistURL, Token: anilist.StaticToken(token)}).Viewer(ctx)
	if err != nil {
		return fmt.Errorf("AniList did not accept the token: %w", err)
	}
	rec := anilist.StoredToken{AccessToken: token, SavedAt: time.Now().UTC(), UserID: user.ID, UserName: user.Name}
	if exp, ok := anilist.TokenExpiry(token); ok {
		rec.ExpiresAt = &exp
	}
	return anilist.SaveStoredToken(ctx, v, rec, cliActor)
}

func secretsClear(ctx context.Context, cfg *config.Config, key string, stdout io.Writer) error {
	if _, err := lookupSecret(cfg, key); err != nil {
		return err
	}
	if !hasKeyFile(cfg) {
		_, err := fmt.Fprintf(stdout, "%s: unchanged (not stored)\n", key)
		return err
	}
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	v, err := secrets.Load(st, cfg.DataDir)
	if err != nil {
		return err
	}
	if key == anilist.SettingToken {
		err = anilist.DeleteToken(ctx, v, cliActor)
	} else {
		err = v.Clear(ctx, key, cliActor)
	}
	if errors.Is(err, store.ErrNotFound) {
		_, err = fmt.Fprintf(stdout, "%s: unchanged (not stored)\n", key)
		return err
	}
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	_, err = fmt.Fprintf(stdout, "%s: cleared\n", key)
	return err
}

// cmdSettings implements "settings get|set".
func cmdSettings(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "get" && args[0] != "set") {
		return errors.New(settingsUsage)
	}
	sub := args[0]
	fs := flag.NewFlagSet("settings "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	var opt settings.SetOptions
	if sub == "set" {
		fs.BoolVar(&opt.IfMissing, "if-missing", false, "leave a setting that already has a value as it is")
		fs.BoolVar(&opt.AllowModeChange, "allow-mode-change", false, "permit changing the mode")
	}
	pos, err := parseInterleaved(fs, args[1:])
	if err != nil {
		return err
	}
	if (sub == "get" && len(pos) > 1) || (sub == "set" && len(pos) != 2) {
		return errors.New(settingsUsage)
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	ctx, stop := provisionContext()
	defer stop()
	st, cfg, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	if sub == "get" {
		keys := config.SettingKeys()
		if len(pos) == 1 {
			keys = pos
		}
		for _, k := range keys {
			v, err := settings.Get(ctx, st, cfg, k)
			if err != nil {
				return err
			}
			src := v.Source
			if v.Restart {
				src += ", applies after a restart"
			}
			if v.Overridden != "" {
				src += ", " + v.Overridden
			}
			if v.Unreadable != "" {
				src += ", the stored value is unreadable (" + v.Unreadable + "); `settings set " + k + " <value>` replaces it"
			}
			val := v.Value
			if val == "" || val == "null" { // an empty text or an unset list or table
				val = "(not set)"
			}
			if _, err := fmt.Fprintf(stdout, "%s = %s (%s)\n", v.Key, val, src); err != nil {
				return err
			}
		}
		return nil
	}
	v, changed, err := settings.Set(ctx, st, cfg, pos[0], pos[1], opt)
	if err != nil {
		return err
	}
	result := "unchanged"
	if changed {
		result = "set"
	}
	_, err = fmt.Fprintf(stdout, "%s: %s (%s)\n", pos[0], result, v.Value)
	return err
}
