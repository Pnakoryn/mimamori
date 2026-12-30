// SPDX-License-Identifier: GPL-3.0-or-later

// Command mimamori is the CLI entrypoint.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "serve":
		err = cmdServe(rest, stdout, stderr)
	case "healthcheck":
		err = cmdHealthcheck(rest, stderr)
	case "config":
		err = cmdConfig(rest, stdout, stderr)
	case "corpus":
		err = cmdCorpus(rest, stdout, stderr)
	case "user":
		err = cmdUser(rest, os.Stdin, stdout, stderr)
	case "secrets":
		err = cmdSecrets(rest, os.Stdin, stdout, stderr)
	case "settings":
		err = cmdSettings(rest, stdout, stderr)
	case "mcp":
		err = cmdMCP(rest, stderr)
	case "doctor":
		err = cmdDoctor(rest, stdout, stderr)
	case "smoke":
		err = cmdSmoke(rest, stdout, stderr)
	case "backup":
		err = cmdBackup(rest, stdout, stderr)
	case "restore":
		err = cmdRestore(rest, stdout, stderr)
	case "version":
		if len(rest) > 0 {
			err = usageError("usage: mimamori version")
			break
		}
		_, err = fmt.Fprintln(stdout, version.String())
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		var u usageError
		if errors.As(err, &u) {
			return 2
		}
		return 1
	}
	return 0
}

// usageError is a command line the command rejects: run exits 2 for it, not 1.
type usageError string

func (u usageError) Error() string { return string(u) }

// noStrayArgs rejects positionals left after fs.Parse: flag stops at the first one, so any
// flag after it was never parsed.
func noStrayArgs(fs *flag.FlagSet, usage string) error {
	if fs.NArg() > 0 {
		return usageError(usage)
	}
	return nil
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage: mimamori <command> [flags]

`+cliPurpose+`

Commands:
  serve      run the service: sync, scan, search and download on a schedule
  healthcheck  exit 0 when the local service answers /healthz with 200 (the container health check)
  corpus     corpus export: your aliases, pins and folder mappings as golden-corpus candidates (opt-in)
  user       user set-password [--password-stdin]: set the web admin password
  config     config check: validate and print the bootstrap file (settings stored in the database win; see settings get)
  secrets    secrets status|set|clear: credentials from a script (values on stdin or from a file, never shown)
  settings   settings get|set [--if-missing]: runtime settings such as base_url
  mcp        [--url URL | --config F] [--token-file F]: stdio MCP server for Claude Desktop, forwards to /mcp of the running service
  doctor     check the setup end to end: config, AniList, nyaa, qBittorrent, path mapping, library
  smoke      functional smoke suite of a deployed instance over its API, with a download canary
  backup     [--to DIR] [--include-secrets]: consistent snapshot of the database and config while the service runs
  restore    DIR [--force] [--with-config]: restore a backup (the service must be stopped)
  version    print version information
`)
}

func addConfigFlag(fs *flag.FlagSet) *string {
	return fs.String("config", config.DefaultPath, "path to the TOML config file")
}

// parseFlags parses fs's flags wherever they stand in args. flag.Parse stops at the first
// positional, so "token revoke x --config path" would leave --config in fs.Args(). An unknown
// flag before the first positional is still an error; after it, only names fs defines are
// flags, so a title word such as "-Ultra Romantic-" stays a positional. "--" ends the flags.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	var flags, pos []string
	rest := fs.Args()
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			pos = append(pos, rest[i+1:]...)
			break
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		f := fs.Lookup(name)
		if !strings.HasPrefix(a, "-") || f == nil {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		if isBool := ok && b.IsBoolFlag(); !hasValue && !isBool && i+1 < len(rest) {
			i++
			flags = append(flags, rest[i])
		}
	}
	return fs.Parse(append(append(flags, "--"), pos...))
}

// loadConfig loads the config file. A missing file is only an error when
// --config was given explicitly; otherwise defaults and MIMAMORI_* env apply.
func loadConfig(fs *flag.FlagSet, path string) (*config.Config, error) {
	explicit := false
	fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "config" })
	cfg, err := config.Load(path, os.LookupEnv)
	if err != nil && !explicit && config.IsNotExist(err) {
		return config.Load("", os.LookupEnv)
	}
	return cfg, err
}

func cmdConfig(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		return errors.New("usage: mimamori config check [--config path]")
	}
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := addConfigFlag(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := noStrayArgs(fs, "usage: mimamori config check [--config path]"); err != nil {
		return err
	}
	cfg, err := loadConfig(fs, *configPath)
	if err != nil {
		return err
	}
	if err := bootstrapProblem(cfg); err != nil {
		return err
	}
	if keys := settings.Ignored(cfg); len(keys) > 0 {
		_, _ = fmt.Fprintf(stderr, "warning: the configuration sets %s; settings are stored in the database: "+
			"the first start imports them once, after that they are set in Settings and these lines are ignored\n", strings.Join(keys, ", "))
	}
	out, err := cfg.Redacted()
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(stdout, configCheckLabel+"\n"+out)
	return err
}

// configCheckLabel heads the output of config check: it prints the file and the environment,
// not the settings the database stores.
const configCheckLabel = "# bootstrap file (settings stored in the database win; see `settings get`)"

// cliPurpose says what the command line is for.
const cliPurpose = "Setup and maintenance. Daily use is in the web UI, the REST API and the agent endpoint."
