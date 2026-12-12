// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/organise"
)

// nyaaCategoryRE is a nyaa category such as "1_2" (planner.category).
var nyaaCategoryRE = regexp.MustCompile(`^[0-9]+_[0-9]+$`)

// placeholderRE is a {...} of folder_template; folderPlaceholders are the ones
// library.FolderName fills.
var placeholderRE = regexp.MustCompile(`\{[^{}]*\}`)

var folderPlaceholders = []string{"{title_romaji}", "{title_english}", "{title_native}", "{title}", "{id}", "{year}"}

var anilistStatuses = []string{"CURRENT", "PLANNING", "COMPLETED", "DROPPED", "PAUSED", "REPEATING"}

// validate resolves secret files and checks every field, joining all
// problems into one error.
func (c *Config) validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	switch {
	case c.Mode == "":
		c.Mode = ModeDryRun
	case !slices.Contains(Modes, c.Mode):
		add("mode: %q is not one of %s", c.Mode, strings.Join(Modes, ", "))
	}
	if c.Approval.Expire <= 0 {
		add("approval.expire: must be positive")
	}
	if _, port, err := net.SplitHostPort(c.Listen); err != nil || port == "" {
		add("listen: %q is not a host:port address (e.g. \"0.0.0.0:8085\")", c.Listen)
	}
	if !isAbs(c.DataDir) {
		if c.DataDir == "" {
			add("data_dir: no data folder: set MIMAMORI_DATA_DIR or data_dir (no home directory to derive a default from)")
		} else {
			add("data_dir: must be an absolute path, got %q", c.DataDir)
		}
	}
	switch {
	case c.LibraryRoot == "":
		// Not required: the setup wizard stores it as a runtime setting (internal/tuning).
	case !isAbs(c.LibraryRoot):
		add("library_root: must be an absolute path, got %q", c.LibraryRoot)
	default:
		if st, err := os.Stat(c.LibraryRoot); err != nil || !st.IsDir() {
			add("library_root: %q is not an existing directory", c.LibraryRoot)
		}
	}
	if c.DownloadDir != "" {
		switch {
		case !isAbs(c.DownloadDir):
			add("download_dir: must be an absolute path, got %q", c.DownloadDir)
		case c.LibraryRoot != "" && within(c.LibraryRoot, c.DownloadDir):
			add("download_dir: %q must be outside library_root %q (the scanner would see partial files)", c.DownloadDir, c.LibraryRoot)
		case c.LibraryRoot != "" && within(c.DownloadDir, c.LibraryRoot):
			add("download_dir: %q must not contain library_root %q", c.DownloadDir, c.LibraryRoot)
		}
	}
	if c.ArchiveRoot != "" {
		if !isAbs(c.ArchiveRoot) {
			add("archive_root: must be an absolute path, got %q", c.ArchiveRoot)
		} else {
			for _, o := range []struct{ name, path string }{{"library_root", c.LibraryRoot}, {"download_dir", c.DownloadDir}} {
				switch {
				case o.path == "":
				case within(o.path, c.ArchiveRoot):
					add("archive_root: %q must be outside %s %q", c.ArchiveRoot, o.name, o.path)
				case within(c.ArchiveRoot, o.path):
					add("archive_root: %q must not contain %s %q", c.ArchiveRoot, o.name, o.path)
				}
			}
		}
	}
	if c.BaseURL != "" {
		if err := checkHTTPURL(c.BaseURL); err != nil {
			add("base_url: %v", err)
		}
	}
	if strings.TrimSpace(c.FolderTemplate) == "" {
		add("folder_template: must not be empty")
	}
	for _, p := range placeholderRE.FindAllString(c.FolderTemplate, -1) {
		if !slices.Contains(folderPlaceholders, p) {
			add("folder_template: unknown placeholder %s (use {title_romaji}, {title_english}, {title_native}, {title}, {id} or {year})", p)
		}
	}

	if len(c.AniList.Statuses) == 0 {
		add("anilist.statuses: must not be empty")
	}
	for _, s := range c.AniList.Statuses {
		if !slices.Contains(anilistStatuses, s) {
			add("anilist.statuses: unknown status %q (valid: %s)", s, strings.Join(anilistStatuses, ", "))
		}
	}
	if p := c.Household.Progress; p != "" && p != "min" && p != "max" {
		add("household.progress: must be \"min\" or \"max\", not %q", p)
	}
	for _, f := range secretFields {
		secret, file := f.get(c)
		if err := resolveSecret(f.key, secret, *file); err != nil {
			errs = append(errs, err)
		}
	}

	q := &c.QBittorrent
	if q.URL != "" {
		if err := checkHTTPURL(q.URL); err != nil {
			add("qbittorrent.url: %v", err)
		}
	}
	for i, m := range q.PathMap {
		switch {
		case m.Local == "" || m.Remote == "":
			add("qbittorrent.path_map[%d]: both local and remote are required", i)
		case !isAbs(m.Local):
			add("qbittorrent.path_map[%d].local: must be an absolute path, got %q", i, m.Local)
		case !isAbsRemote(m.Remote):
			add(`qbittorrent.path_map[%d].remote: must be an absolute path as qBittorrent sees it (e.g. "/downloads/anime", 'D:\Anime' or '\\nas\share\anime'), got %q`, i, m.Remote)
		}
	}

	if err := checkHTTPURL(c.Nyaa.BaseURL); err != nil {
		add("nyaa.base_url: %v", err)
	}
	if c.Nyaa.MinInterval < 0 {
		add("nyaa.min_interval: must not be negative")
	}
	if err := checkHTTPURL(c.AnimeTosho.BaseURL); err != nil {
		add("animetosho.base_url: %v", err)
	}
	if c.AnimeTosho.MinInterval < 0 {
		add("animetosho.min_interval: must not be negative")
	}
	if _, err := organise.ParseMode(c.Organise.Mode); err != nil {
		add("organise.mode: %v", err)
	}
	if c.Organise.Layout != "" && c.Organise.Layout != LayoutJellyfin {
		add("organise.layout: %q is not allowed (use \"\" for off or %q)", c.Organise.Layout, LayoutJellyfin)
	}
	if _, err := organise.ParseTemplate(c.Organise.Template); err != nil {
		add("organise.template: %v", err)
	}
	if r := strings.TrimSpace(c.Upgrades.CutoffResolution); r != "" && !validResolution(r) {
		add("upgrades.cutoff_resolution: %q is not a resolution (e.g. \"1080p\")", r)
	}
	if c.Upgrades.CutoffGroupRank < 0 {
		add("upgrades.cutoff_group_rank: must be >= 0, got %d", c.Upgrades.CutoffGroupRank)
	}
	if err := c.Gates.Validate(); err != nil {
		errs = append(errs, err)
	}
	c.validateAuth(add)
	c.validateNotify(&errs)
	if c.Nyaa.Filter < 0 || c.Nyaa.Filter > 2 {
		add("nyaa.filter: must be 0 (none), 1 (no remakes) or 2 (trusted only), got %d", c.Nyaa.Filter)
	}
	if !nyaaCategoryRE.MatchString(c.Planner.Category) {
		add("planner.category: %q is not a nyaa category such as \"1_2\"", c.Planner.Category)
	}
	pl := &c.Planner
	if pl.FeedInterval < Duration(time.Minute) {
		add("planner.feed_interval: must be at least 1m, got %s", pl.FeedInterval)
	}
	for _, r := range c.Preferences.Resolution {
		if !validResolution(r) {
			add("preferences.resolution: %q is not a resolution (e.g. \"1080p\")", r)
		}
	}
	if c.Dispatch.StallTimeout <= 0 {
		add("dispatch.stall_timeout: must be positive")
	}
	for _, d := range []struct {
		key string
		v   Duration
	}{
		{"schedule.anilist_sync", c.Schedule.AniListSync},
		{"schedule.backfill", c.Schedule.Backfill},
		{"schedule.track", c.Schedule.Track},
	} {
		if d.v < Duration(time.Second) {
			add("%s: must be at least 1s, got %s", d.key, d.v)
		}
	}
	if c.Backup.Enabled {
		if c.Backup.Interval < Duration(time.Minute) {
			add("backup.interval: must be at least 1m, got %s", c.Backup.Interval)
		}
		if c.Backup.Keep < 1 {
			add("backup.keep: must be at least 1, got %d", c.Backup.Keep)
		}
	}
	if c.Backup.Dir != "" && !isAbs(c.Backup.Dir) {
		add("backup.dir: must be an absolute path, got %q", c.Backup.Dir)
	}

	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("invalid configuration:\n  %w", joinIndented(errs))
}

func joinIndented(errs []error) error {
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.Error()
	}
	return errors.New(strings.Join(msgs, "\n  "))
}

// isAbs accepts POSIX absolute paths on every OS (qBittorrent may run
// elsewhere) in addition to the host's own notion.
func isAbs(p string) bool {
	return strings.HasPrefix(p, "/") || filepath.IsAbs(p)
}

// isAbsRemote reports whether p is an absolute path on the download client's side, which
// may be another OS: POSIX ("/data"), Windows drive-absolute ("D:\Anime", "D:/Anime") or UNC
// ("\\nas\share", "//nas/share"). Drive-relative paths such as "D:Anime" are not absolute.
func isAbsRemote(p string) bool {
	switch {
	case strings.HasPrefix(p, "/"):
		return true
	case strings.HasPrefix(p, `\\`):
		return strings.Trim(p, `\/`) != ""
	case len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/'):
		return true
	}
	return false
}

// IsAbsRemote is isAbsRemote for the forms that take a folder mapping.
func IsAbsRemote(p string) bool { return isAbsRemote(p) }

func isASCIILetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

// CheckHTTPURL reports whether raw is an http(s) URL with a host. The error quotes raw, so do
// not show it for a URL that is a secret.
func CheckHTTPURL(raw string) error { return checkHTTPURL(raw) }

func checkHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a valid URL: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q must be an http(s) URL such as \"http://host:8080\"", raw)
	}
	return nil
}

// resolveSecret reads the secret from file when one is configured.
func resolveSecret(name string, dst *Secret, file string) error {
	if file == "" {
		return nil
	}
	if *dst != "" {
		return fmt.Errorf("%s: set either the value or %s_file, not both", name, name)
	}
	b, err := os.ReadFile(file) //nolint:gosec // G304: *_file path is set by the operator in the config
	if err != nil {
		return fmt.Errorf("%s_file: %w", name, err)
	}
	v := strings.TrimRight(string(b), "\r\n")
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("%s_file: %q is empty", name, file)
	}
	*dst = Secret(v)
	return nil
}

// validateAuth checks the [auth] section.
func (c *Config) validateAuth(add func(format string, a ...any)) {
	a := &c.Auth
	switch a.Mode {
	case AuthPassword, AuthNone:
	default:
		add("auth.mode: %q is not %q or %q", a.Mode, AuthPassword, AuthNone)
	}
	if a.Mode == AuthNone && !isLoopbackListen(c.Listen) {
		add("auth.mode: %q needs a loopback listen (127.0.0.1 or ::1), got listen %q; use auth.mode %q", AuthNone, c.Listen, AuthPassword)
	}
	if a.SessionTTL <= 0 {
		add("auth.session_ttl: must be positive")
	}
	switch a.CookieSecure {
	case "auto", "always", "never":
	default:
		add("auth.cookie_secure: %q is not \"auto\", \"always\" or \"never\"", a.CookieSecure)
	}
	if a.LoginMaxFailures < 1 {
		add("auth.login_max_failures: must be at least 1")
	}
	if a.LoginWindow <= 0 {
		add("auth.login_window: must be positive")
	}
}

// validateNotify checks the channel URLs (their files were read with the other secrets).
func (c *Config) validateNotify(errs *[]error) {
	for _, u := range []struct {
		key string
		v   Secret
	}{{"notify.ntfy.url", c.Notify.Ntfy.URL}, {"notify.discord.url", c.Notify.Discord.URL}, {"notify.webhook.url", c.Notify.Webhook.URL}} {
		if u.v == "" {
			continue
		}
		if err := checkHTTPURL(u.v.Reveal()); err != nil {
			// The URL is a secret (it often holds a token): do not echo it.
			*errs = append(*errs, fmt.Errorf("%s: must be an http(s) URL with a host", u.key))
		}
	}
}

// within reports whether path is dir or lies below it (purely lexical).
func within(dir, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// CutoffProblem says why the upgrade cutoff resolution is not one of resolutions ("" when it
// is, or when either is unset). The engine ranks by the stored ranking (presets and the
// ranking editor rewrite it), not by preferences.resolution, so the caller passes the
// resolutions of that effective ranking; the config load, which runs before the database,
// cannot, so the check lives on the save path (settings.SaveProblems) and at start. It is
// kept out of validate: it rejects a save, but a value stored earlier only logs a warning.
func (c *Config) CutoffProblem(resolutions []string) string {
	r := strings.TrimSpace(c.Upgrades.CutoffResolution)
	if r == "" || len(resolutions) == 0 || !validResolution(r) {
		return ""
	}
	h := resolutionHeight(r)
	for _, p := range resolutions {
		if validResolution(p) && resolutionHeight(p) == h {
			return ""
		}
	}
	return fmt.Sprintf("upgrades.cutoff_resolution: %q is not one of the preferred resolutions (%s)", r, strings.Join(resolutions, ", "))
}

// resolutionHeight reads a resolution accepted by validResolution as a height.
func resolutionHeight(s string) int {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "4k" || l == "uhd" {
		return 2160
	}
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(l, "p"), "i"))
	return n
}

// validResolution accepts what rules.ParseResolution reads ("1080p", "720", "4K"); rules
// cannot be imported here.
func validResolution(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "4k" || l == "uhd" {
		return true
	}
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(l, "p"), "i"))
	return err == nil && n > 0
}

// isLoopbackListen reports whether every address listen resolves to is loopback. An empty host,
// 0.0.0.0 and :: are not (fail closed); an unresolvable host is not either.
//
//nolint:contextcheck // config validation takes no context; the lookup is bounded by its own timeout
func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IP.IsLoopback() {
			return false
		}
	}
	return true
}
