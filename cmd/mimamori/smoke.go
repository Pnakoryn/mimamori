// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Pnakoryn/mimamori/internal/smoke"
)

const smokeUsage = `usage: mimamori smoke [flags] <instance-url>

The functional smoke suite of a deployed instance (docs/DEPLOY.md, "Functional smoke suite"):
connections, list handling, library, plan sanity, a download canary and idempotency. It
never changes the mode. Exits 1 when a check fails.
With --quick it only probes GET /healthz, /api/status and /api/doctor.

Secrets are read from files or the environment, never from flags:
  SMOKE_TOKEN or SMOKE_TOKEN_FILE                  API token of the instance (Settings, System: API tokens and agent access)
  SMOKE_ANILIST_TOKEN or SMOKE_ANILIST_TOKEN_FILE  AniList token, to count the list directly

Flags:
`

// cmdSmoke implements "smoke": run the functional smoke suite against an instance.
func cmdSmoke(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, smokeUsage)
		fs.PrintDefaults()
	}
	tokenFile := fs.String("token-file", "", "file holding the API token (instead of SMOKE_TOKEN)")
	anilistFile := fs.String("anilist-token-file", "", "file holding an AniList token of the list's user (instead of SMOKE_ANILIST_TOKEN)")
	baselinePath := fs.String("baseline", "", "baseline file of the last successful run (read; see --update-baseline)")
	update := fs.Bool("update-baseline", false, "write the baseline file when no check failed")
	jsonPath := fs.String("json", "", "write the report as JSON to this file")
	var allow multiFlag
	fs.Var(&allow, "allow", "doctor check (shell glob) that may warn or skip; repeatable, also SMOKE_ALLOW (comma-separated)")
	planTimeout := fs.Duration("plan-timeout", smoke.DefaultPlanTimeout, "time budget of the plan preview")
	maxWanted := fs.Int("max-wanted", smoke.DefaultMaxWanted, "fail when more episodes than this are wanted")
	tolerance := fs.Float64("tolerance", smoke.DefaultTolerance, "how far the identified ratio may fall below the baseline (0.02 = 2 points)")
	maxGrowth := fs.Int("max-growth", smoke.DefaultMaxGrowth, "fail when this many more series need attention or folders are unmapped")
	noCanary := fs.Bool("no-canary", false, "skip the download canary")
	noSync := fs.Bool("no-sync", false, "plan without syncing the AniList list first")
	qbitRoot := fs.String("qbit-root", "", `library root as qBittorrent sees it (e.g. 'Z:\Anime'): the canary's save path must lie below it`)
	poll := fs.Duration("poll", 3*time.Second, "interval of the plan polling")
	quick := fs.Bool("quick", false, "only GET /healthz, /api/status and /api/doctor; exit 0 when all are healthy")
	quiet := fs.Bool("quiet", false, "no progress lines on stderr")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("one instance URL is required")
	}
	if *quick {
		return smokeQuick(fs.Arg(0), *tokenFile, stdout)
	}
	if *update && *baselinePath == "" {
		return errors.New("--update-baseline needs --baseline")
	}
	token, err := secretFrom("SMOKE_TOKEN", *tokenFile)
	if err != nil {
		return err
	}
	if v := os.Getenv("SMOKE_ALLOW"); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				allow = append(allow, p)
			}
		}
	}
	cfg := smoke.Config{BaseURL: fs.Arg(0), Token: token, Allow: allow, PlanTimeout: *planTimeout, NoSync: *noSync,
		MaxWanted: *maxWanted, Tolerance: *tolerance, MaxGrowth: *maxGrowth, NoCanary: *noCanary, QBitRoot: *qbitRoot,
		Poll: *poll}
	if !*quiet {
		cfg.Log = stderr
	}
	alToken, err := secretFrom("SMOKE_ANILIST_TOKEN", *anilistFile)
	if err != nil {
		return err
	}
	if alToken != "" {
		cfg.AniList = smoke.NewAniList(anilistURL, alToken, nil)
	}
	if *baselinePath != "" {
		if cfg.Baseline, err = smoke.LoadBaseline(*baselinePath); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := smoke.Run(ctx, cfg)
	if err != nil {
		return err
	}
	if err := rep.WriteTable(stdout); err != nil {
		return err
	}
	if *jsonPath != "" {
		f, err := os.Create(*jsonPath)
		if err != nil {
			return err
		}
		werr := rep.WriteJSON(f)
		if err := errors.Join(werr, f.Close()); err != nil {
			return err
		}
	}
	if rep.Failed() {
		return errors.New("smoke suite failed")
	}
	if *update && rep.Baseline != nil {
		if err := smoke.SaveBaseline(*baselinePath, rep.Baseline); err != nil {
			return fmt.Errorf("write the baseline: %w", err)
		}
		_, _ = fmt.Fprintf(stderr, "smoke: baseline written to %s\n", *baselinePath)
	}
	return nil
}

// smokeQuick probes /healthz, /api/status and /api/doctor of an instance.
func smokeQuick(url, tokenFile string, stdout io.Writer) error {
	token, err := secretFrom("SMOKE_TOKEN", tokenFile)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := smoke.Quick(ctx, smoke.Config{BaseURL: url, Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}}); err != nil {
		return fmt.Errorf("smoke --quick: %w", err)
	}
	_, _ = fmt.Fprintln(stdout, "smoke --quick: healthz, status and doctor are healthy")
	return nil
}

// secretFrom reads a secret from the file (when given), else from the variable or the file
// named by <variable>_FILE. Surrounding white space is dropped.
func secretFrom(env, file string) (string, error) {
	if file == "" {
		if v := os.Getenv(env); v != "" {
			return strings.TrimSpace(v), nil
		}
		file = os.Getenv(env + "_FILE")
	}
	if file == "" {
		return "", nil
	}
	b, err := os.ReadFile(file) //nolint:gosec // G304: path is the operator's command-line flag
	if err != nil {
		return "", fmt.Errorf("read %s file: %w", env, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
