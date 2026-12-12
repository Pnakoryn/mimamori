// SPDX-License-Identifier: GPL-3.0-or-later

// Package doctor checks a setup end to end: config, data dir and database,
// AniList, nyaa.si, qBittorrent (including path mapping) and the library.
// It never touches the user's data; the only things it creates are short-lived
// scratch files and folders of its own, which it removes again. The CLI prints
// a Report; the web UI can render the same Report later.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/secrets"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Status is the outcome of one check.
type Status string

// Check outcomes.
const (
	Pass Status = "pass"
	Warn Status = "warn"
	Fail Status = "fail"
	Skip Status = "skip" // not run because something it depends on failed
)

// Result is one check's outcome.
type Result struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	// Detail says what was found, or what went wrong.
	Detail string `json:"detail"`
	// Hint says how to fix a warning or failure. It names a page, never a command: the web
	// UI and the API show it.
	Hint string `json:"hint,omitempty"`
	// Link is the path of the page that fixes it (the page Hint names), if any.
	Link string `json:"link,omitempty"`
	// CLIHint, when set, is what the command line prints instead of Hint (it may name a
	// command).
	CLIHint string `json:"-"`
}

// Report is the ordered list of results.
type Report struct {
	Results []Result `json:"results"`
}

// Failed reports whether any check failed.
func (r *Report) Failed() bool { return r.count(Fail) > 0 }

func (r *Report) count(s Status) int {
	n := 0
	for _, res := range r.Results {
		if res.Status == s {
			n++
		}
	}
	return n
}

// Body is the JSON form of a report, shared by `doctor --json` and GET /api/doctor.
type Body struct {
	Failed  bool     `json:"failed"`
	Results []Result `json:"results"`
}

// Body returns the JSON form of the report; Results is never null.
func (r *Report) Body() Body {
	res := r.Results
	if res == nil {
		res = []Result{}
	}
	return Body{Failed: r.Failed(), Results: res}
}

func (r *Report) add(res Result) { r.Results = append(r.Results, res) }

// Write prints the report as text.
func (r *Report) Write(w io.Writer) {
	for _, res := range r.Results {
		_, _ = fmt.Fprintf(w, "[%-4s] %s: %s\n", strings.ToUpper(string(res.Status)), res.Name, res.Detail)
		hint := res.Hint
		if res.CLIHint != "" {
			hint = res.CLIHint
		}
		if hint != "" && (res.Status == Warn || res.Status == Fail) {
			_, _ = fmt.Fprintf(w, "       fix: %s\n", hint)
		}
	}
	_, _ = fmt.Fprintf(w, "\n%d passed, %d warnings, %d failed, %d skipped\n",
		r.count(Pass), r.count(Warn), r.count(Fail), r.count(Skip))
}

// Options configure a run.
type Options struct {
	// Config is the loaded configuration. When it could not be loaded, set ConfigErr
	// instead; the report then holds that single failure.
	Config    *config.Config
	ConfigErr error
	// Store is reused when set; otherwise the database in data_dir is opened for the
	// run. The caller keeps ownership.
	Store *store.Store
	// Secrets is the secret store; when nil it is opened from data_dir (never created).
	// The checks use the credentials and settings changed in the web UI, like the service.
	Secrets *secrets.Vault
	// AniListURL overrides the GraphQL endpoint (tests).
	AniListURL string
	// HTTP is used for all outgoing requests; nil means a default client.
	HTTP *http.Client
	// CheckTimeout bounds each check; zero means 30 seconds.
	CheckTimeout time.Duration
	// Only restricts the run to the named groups of checks (see the Check constants);
	// empty runs everything.
	Only []string
}

// Groups of checks that Options.Only can select. They are named like the credential
// groups (secrets.Group*), whose test buttons run them.
const (
	CheckQBittorrent = "qbittorrent" // login, category and path mapping
	CheckAniList     = "anilist"     // the token (Viewer) and rate limit
	CheckNotify      = "notify"      // sends a test notification; never part of a full run
	CheckNyaa        = "nyaa"        // one search with the nyaa settings (Settings, Release sources)
)

// Run executes every check in order. Checks never abort the run; a failed check
// makes the checks that depend on it report Skip.
func Run(ctx context.Context, o Options) *Report {
	rep := &Report{}
	if o.ConfigErr != nil || o.Config == nil {
		err := o.ConfigErr
		if err == nil {
			err = errors.New("no configuration")
		}
		rep.add(Result{Name: "config", Status: Fail, Detail: err.Error(),
			Hint: "fix the config file (see config.example.toml) and run `mimamori config check`"})
		return rep
	}
	// As at start (openStore): an unusable integration in the bootstrap file stops the
	// service, so name it and import nothing.
	if bad := settings.IntegrationProblems(o.Config.Loaded()); len(bad) > 0 {
		k := settings.SortedKeys(bad)[0]
		rep.add(Result{Name: "config", Status: Fail, Detail: "config file: " + k + ": " + bad[k].Error(),
			Hint: "fix the file (see config.example.toml); the service will not start until then"})
		return rep
	}
	if o.CheckTimeout <= 0 {
		o.CheckTimeout = 30 * time.Second
	}
	r := &runner{o: o, cfg: o.Config, rep: rep}
	defer r.close()

	if len(o.Only) > 0 {
		// Only the store the caller passed is used: a restricted run touches no files.
		r.st = o.Store
		r.applyStored(ctx, true)
		r.checkSecrets(ctx, true)
		if slices.Contains(o.Only, CheckAniList) {
			r.checkAniList(ctx)
		}
		if slices.Contains(o.Only, CheckQBittorrent) {
			r.checkQBittorrent(ctx)
		}
		if slices.Contains(o.Only, CheckNotify) {
			r.checkNotify(ctx)
		}
		if slices.Contains(o.Only, CheckNyaa) {
			r.checkNyaa(ctx)
		}
		return rep
	}
	r.checkDataDir(ctx)
	r.checkDatabase(ctx)
	if r.dbOK {
		r.applyStored(ctx, false)
	}
	r.checkConfig(ctx)
	if r.dbOK {
		r.checkSettings(ctx)
		r.checkSecrets(ctx, false)
	}
	r.checkAniList(ctx)
	r.checkLists(ctx)
	r.checkMediaServers(ctx)
	r.checkNyaa(ctx)
	r.checkQBittorrent(ctx)
	r.checkLibrary(ctx)
	r.checkDownloadDir(ctx)
	r.checkMinFreeSpace(ctx)
	r.checkMCP(ctx)
	return rep
}

type runner struct {
	o   Options
	cfg *config.Config
	rep *Report

	st       *store.Store
	vault    *secrets.Vault
	ownStore bool
	dataOK   bool
	dbOK     bool
}

func (r *runner) close() {
	if r.ownStore && r.st != nil {
		_ = r.st.Close()
	}
}

// step runs one check under its own timeout.
func (r *runner) step(ctx context.Context, name string, fn func(ctx context.Context) Result) Result {
	ctx, cancel := context.WithTimeout(ctx, r.o.CheckTimeout)
	defer cancel()
	res := fn(ctx)
	res.Name = name
	r.rep.add(res)
	return res
}

func pass(format string, a ...any) Result {
	return Result{Status: Pass, Detail: fmt.Sprintf(format, a...)}
}

func warn(hint, format string, a ...any) Result {
	return Result{Status: Warn, Detail: fmt.Sprintf(format, a...), Hint: hint}
}

func fail(hint, format string, a ...any) Result {
	return Result{Status: Fail, Detail: fmt.Sprintf(format, a...), Hint: hint}
}

// paged gives res the page that fixes it and the command-line hint printed instead of its Hint.
func paged(res Result, link, cliHint string) Result {
	res.Link, res.CLIHint = link, cliHint
	return res
}

// Pages the hints link to.
const (
	pageAniList     = "/settings/lists#c-anilist"
	pageConnections = "/settings"
	pagePlan        = "/plan"
	pageSettings    = "/settings"
	pageServer      = "/settings/system#server"

	pageLists         = "/settings/lists"
	pageClient        = "/settings/client"
	pageSources       = "/settings/sources"
	pageNyaa          = pageSources + "#c-sources-nyaa"
	pageLibrary       = "/settings/library"
	pageFolders       = pageLibrary + "#folders"
	pageMediaServer   = pageLibrary + "#media-server"
	pageNotifications = "/settings/notifications"
	pageDownloads     = "/settings/downloads"
	pageQuality       = "/settings/quality"
	pageSystem        = "/settings/system"
)

// pageNames names the Settings pages as the navigation does, for hints.
var pageNames = map[string]string{
	pageLists: "Lists", pageClient: "Download client", pageSources: "Release sources",
	pageLibrary: "Library", pageNotifications: "Notifications", pageDownloads: "What to download",
	pageQuality: "Quality", pageSystem: "System",
}

// settingPages maps the settings keys, by the key or its section, to their Settings page
// (docs/UI.md "Where a setting lives").
var settingPages = map[string]string{
	"anilist": pageLists, "household": pageLists, "lists": pageLists,
	"qbittorrent": pageClient, "client": pageClient,
	"nyaa": pageSources, "animetosho": pageSources, "sources": pageSources, "planner.category": pageSources,
	"library_root": pageLibrary, "download_dir": pageLibrary, "archive_root": pageLibrary, "folder_template": pageLibrary,
	"min_free_space": pageLibrary, "organise": pageLibrary, "media_servers": pageLibrary,
	"notify": pageNotifications,
	"mode":   pageDownloads, "approval": pageDownloads, "gates": pageDownloads, "wanted": pageDownloads, "dispatch": pageDownloads,
	"preferences": pageQuality, "upgrades": pageQuality,
	"api": pageSystem, "auth": pageSystem, "backup": pageSystem, "base_url": pageSystem, "schedule": pageSystem,
	"planner.feed_interval": pageSystem,
}

// settingPage is the Settings page of a setting key: the page of the key, else of its
// section; Overview for an unknown key.
func settingPage(key string) string {
	if p, ok := settingPages[key]; ok {
		return p
	}
	if section, _, ok := strings.Cut(key, "."); ok {
		if p, ok := settingPages[section]; ok {
			return p
		}
	}
	return pageSettings
}

// listAnchor is the id of the card of a list instance on the Lists page, as the web UI names it.
func listAnchor(name string) string {
	return "c-lists-" + strings.NewReplacer(".", "-", "_", "-").Replace(name)
}

// underSettings is the hint's "under Settings, <page>" for a page path (with or without anchor).
func underSettings(link string) string {
	path, _, _ := strings.Cut(link, "#")
	if path == pageSettings {
		return "under Settings"
	}
	return "under Settings, " + pageNames[path]
}

func skip(why string) Result { return Result{Status: Skip, Detail: why} }

func (r *runner) httpClient() *http.Client {
	if r.o.HTTP != nil {
		return r.o.HTTP
	}
	return &http.Client{Timeout: r.o.CheckTimeout}
}
