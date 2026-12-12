// SPDX-License-Identifier: GPL-3.0-or-later

// Package config loads and validates the bootstrap configuration: a TOML file,
// overridden by MIMAMORI_* environment variables, with secrets optionally read
// from files.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/organise"
)

// DefaultPath is where the config file is looked up when --config is not given.
const DefaultPath = "/etc/mimamori/config.toml"

// EnvPrefix prefixes every environment override.
const EnvPrefix = "MIMAMORI"

// Secret is a string that never prints itself.
type Secret string

const redacted = "<redacted>"

// String implements fmt.Stringer.
func (s Secret) String() string { return s.mask() }

// GoString implements fmt.GoStringer.
func (s Secret) GoString() string { return `config.Secret("` + s.mask() + `")` }

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.mask()) }

// MarshalText implements encoding.TextMarshaler, used by TOML and JSON output.
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.mask()), nil }

// Reveal returns the actual secret value.
func (s Secret) Reveal() string { return string(s) }

func (s Secret) mask() string {
	if s == "" {
		return ""
	}
	return redacted
}

// Duration is a time.Duration written as a string such as "3s" in TOML.
type Duration time.Duration

// Std returns the value as a time.Duration.
func (d Duration) Std() time.Duration { return time.Duration(d) }

// String implements fmt.Stringer.
func (d Duration) String() string { return time.Duration(d).String() }

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler. It accepts what ParseHumanDuration does.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := ParseHumanDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q (use e.g. \"3s\", \"15m\", \"7d\")", b)
	}
	*d = Duration(v)
	return nil
}

// Human returns the shortest exact form for a settings page: "7d", "48h" is "2d", "1h30m",
// "15m", "0". Days are used only for a whole number of days of two or more.
func (d Duration) Human() string {
	v := time.Duration(d)
	if v == 0 {
		return "0"
	}
	const day = 24 * time.Hour
	if v >= 2*day && v%day == 0 {
		return strconv.FormatInt(int64(v/day), 10) + "d"
	}
	var sb strings.Builder
	if v < 0 {
		sb.WriteByte('-')
		v = -v
	}
	for _, u := range []struct {
		unit time.Duration
		name string
	}{{time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if n := v / u.unit; n > 0 {
			sb.WriteString(strconv.FormatInt(int64(n), 10) + u.name)
			v -= n * u.unit
		}
	}
	if v > 0 { // below a second: the Go form is already short
		return time.Duration(d).String()
	}
	return sb.String()
}

var (
	humanWord = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(days?|hours?|hrs?|minutes?|mins?|seconds?|secs?)\b`)
	humanDays = regexp.MustCompile(`^(?:(\d+)d)?(.*)$`)
)

// ParseHumanDuration reads a duration as typed on a settings page or in the config file: the
// Go form ("168h0m0s", "15m"), days ("7d", "7 days"), words ("2 hours", "15 min") and
// concatenations ("1d12h").
func ParseHumanDuration(s string) (time.Duration, error) {
	bad := fmt.Errorf("invalid duration %q: use e.g. 7d, 48h, 15m", s)
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return 0, bad
	}
	if v, err := time.ParseDuration(t); err == nil {
		return v, nil
	}
	t = humanWord.ReplaceAllStringFunc(t, func(m string) string {
		p := humanWord.FindStringSubmatch(m)
		return p[1] + string(p[2][0])
	})
	t = strings.Join(strings.Fields(t), "")
	m := humanDays.FindStringSubmatch(t)
	var days time.Duration
	if m[1] != "" {
		n, err := strconv.ParseInt(m[1], 10, 32)
		if err != nil {
			return 0, bad
		}
		const day = 24 * time.Hour
		if n > int64(math.MaxInt64/day) || n < int64(math.MinInt64/day) {
			return 0, bad
		}
		days = time.Duration(n) * day
	}
	rest := time.Duration(0)
	if m[2] != "" {
		v, err := time.ParseDuration(m[2])
		if err != nil {
			return 0, bad
		}
		rest = v
	} else if m[1] == "" {
		return 0, bad
	}
	sum := days + rest
	if (rest > 0 && sum < days) || (rest < 0 && sum > days) {
		return 0, bad
	}
	return sum, nil
}

// ByteSize is a number of bytes written as a string such as "20GiB" in TOML (or a plain
// number of bytes). Units are binary: KB, MB, GB, TB and their KiB… forms all mean 1024^n.
type ByteSize int64

// MarshalText implements encoding.TextMarshaler.
func (b ByteSize) MarshalText() ([]byte, error) { return []byte(strconv.FormatInt(int64(b), 10)), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (b *ByteSize) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	m := byteSizeRE.FindStringSubmatch(s)
	if m == nil {
		return fmt.Errorf("invalid size %q (use e.g. \"20GiB\", \"500MB\" or a number of bytes)", text)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return fmt.Errorf("invalid size %q", text)
	}
	mult := map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}[strings.ToUpper(m[2])]
	*b = ByteSize(n * mult)
	return nil
}

var byteSizeRE = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)\s*([KMGT]?)(?:i?B)?$`)

// PathMapping translates a path as seen by mimamori (Local) into the
// path as seen by qBittorrent (Remote).
type PathMapping struct {
	Local  string `toml:"local" json:"local"`
	Remote string `toml:"remote" json:"remote"`
}

// Config is the configuration a command runs with. Load fills it from the file and the
// environment; of that, only the bootstrap keys (data_dir, listen, auth.mode) and the
// secrets are used. Every other field is a setting (settings.go): once the database is open,
// internal/settings replaces them by the values stored there (or the built-in defaults).
// The file's values of the settings are imported into the database once (ADR 0006 §4).
type Config struct {
	Listen  string `toml:"listen"`
	DataDir string `toml:"data_dir"`
	// DataDirRule names the rule that picked DataDir (Rule* constants); set by Load.
	DataDirRule    string `toml:"-"`
	LibraryRoot    string `toml:"library_root"`
	FolderTemplate string `toml:"folder_template"`
	// DownloadDir is an optional local folder for incomplete downloads (docs/DESIGN.md §4.2.4).
	// qBittorrent downloads there and moves finished files to the series folder itself;
	// for clients that cannot, mimamori copies them after completion.
	DownloadDir string `toml:"download_dir"`
	// ArchiveRoot is an optional folder that the folders of shows marked COMPLETED on the
	// AniList list move to, out of library_root. Empty: archiving off. It must be
	// outside library_root and download_dir, and contain neither.
	ArchiveRoot string `toml:"archive_root"`
	// MinFreeSpace is the free space library_root and download_dir must keep (0: no guard).
	// Below it new downloads pause and the owner is notified once (docs/DESIGN.md §4.2.10).
	MinFreeSpace ByteSize `toml:"min_free_space"`
	// Mode is what a run does with its picks: "dry_run" (record them, change nothing),
	// "approve" (queue them for approval, add one when it is approved) or "auto" (add them).
	// Empty (a Config built without Load or Defaults) means auto.
	Mode string `toml:"mode"`
	// BaseURL is the address the browser reaches this service at (e.g. "https://anime.lan").
	// It enables the AniList authorization-code flow, whose callback is BaseURL + /auth/anilist/callback.
	BaseURL string `toml:"base_url"`

	AniList     AniList     `toml:"anilist"`
	QBittorrent QBittorrent `toml:"qbittorrent"`
	// Client selects another download client than the one the [qbittorrent] section
	// configures: a '[client]' table with 'type = "transmission"'; the keys other than type and
	// name are the adapter's settings. Without it [qbittorrent] is the client.
	Client     map[string]any `toml:"client"`
	Nyaa       Nyaa           `toml:"nyaa"`
	AnimeTosho AnimeTosho     `toml:"animetosho"`
	// Sources are the additional release sources, one table per instance ('[[sources]]' with
	// 'type = "..."'): the keys other than type and name are the adapter's settings, decoded
	// when the adapter is built (internal/adapters). nyaa and animetosho keep their own sections.
	Sources []map[string]any `toml:"sources"`
	// Metadata are the metadata providers recognition merges titles from, one table per
	// instance ('[[metadata]]' with 'type = "offline"' or "anilist"); the keys other than
	// type, name and enabled are the adapter's settings. None is configured by default.
	Metadata []map[string]any `toml:"metadata"`
	// Lists are the additional anime lists, one table per instance ('[[lists]]' with
	// 'type = "..."', for example "stublist"). The AniList list keeps its own [anilist] section.
	Lists []map[string]any `toml:"lists"`
	// Household says how several list accounts that list the same series combine.
	Household Household `toml:"household"`
	// MediaServers are the media servers, one table per instance ('[[media_servers]]' with
	// 'type = "jellyfin"'): a library refresh after downloads complete. The keys other than type, name and enabled are the adapter's.
	MediaServers []map[string]any `toml:"media_servers"`
	Preferences  Preferences      `toml:"preferences"`
	Planner      Planner          `toml:"planner"`
	Dispatch     Dispatch         `toml:"dispatch"`
	Schedule     Schedule         `toml:"schedule"`
	Backup       Backup           `toml:"backup"`
	Organise     Organise         `toml:"organise"`
	Auth         Auth             `toml:"auth"`
	Notify       Notify           `toml:"notify"`
	Approval     Approval         `toml:"approval"`
	API          API              `toml:"api"`
	// Upgrades replace files on disk by strictly better releases (off by default).
	Upgrades Upgrades `toml:"upgrades"`
	// Gates decide which missing episodes may be downloaded (internal/gates); the UI and
	// the API store overrides over this section.
	Gates gates.Config `toml:"gates"`

	// Path is the config file Load read ("" when there was none). Backups copy it.
	Path string `toml:"-"`

	// origins records where each secret set by the configuration came from (Load).
	origins map[string]Origin
	// explicit are the settings the file or the environment sets (Load); fromEnv marks
	// the ones the environment sets.
	explicit []string
	fromEnv  map[string]bool
	// base is the configuration the stored settings were laid over (WithBase); loaded is
	// the configuration as Load read it (Bootstrap).
	base, loaded *Config
}

// Run modes (Config.Mode).
const (
	ModeDryRun  = "dry_run" // plan and record decisions; the download client is never contacted
	ModeApprove = "approve" // queue the picks; nothing is added until the user approves it
	ModeAuto    = "auto"    // add the picks to the download client
)

// Modes lists the valid values of Config.Mode.
var Modes = []string{ModeDryRun, ModeApprove, ModeAuto}

// EffectiveMode is Mode, or auto when it is empty.
func (c *Config) EffectiveMode() string {
	if c.Mode != "" {
		return c.Mode
	}
	return ModeAuto
}

// DryRun reports whether the download client is never contacted: Mode is "dry_run".
func (c *Config) DryRun() bool { return c.Mode == ModeDryRun }

// Approval configures the approval queue of mode "approve" (docs/DESIGN.md §4.2.9).
type Approval struct {
	// Expire is how long a pick waits for a decision before it expires; an expired pick
	// can be queued again by a later run.
	Expire Duration `toml:"expire"`
}

// Upgrades configures quality upgrades (docs/DESIGN.md §4.2.13): a release that is
// strictly better than the file on disk is downloaded and replaces it once complete.
type Upgrades struct {
	// Enabled turns upgrades on; off by default.
	Enabled bool `toml:"enabled"`
	// CutoffResolution: a file at this resolution preference or better has reached the
	// cutoff (with CutoffGroupRank). Empty means the first of preferences.resolution.
	CutoffResolution string `toml:"cutoff_resolution"`
	// CutoffGroupRank: a file from a group ranked this or better has reached the cutoff (with
	// CutoffResolution); 0 leaves the group out of the cutoff. Without a group list the group
	// condition always holds.
	CutoffGroupRank int `toml:"cutoff_group_rank"`
	// SkipWatched leaves episodes at or before the list progress alone.
	SkipWatched bool `toml:"skip_watched"`
}

// Auth modes.
const (
	AuthPassword = "password" // admin password, session cookie, API tokens
	AuthNone     = "none"     // no authentication; only on a loopback listen
)

// API holds the switches of the JSON API (docs/API.md, "Debug endpoints").
type API struct {
	// MCP serves the MCP endpoint /mcp (docs/AGENTS.md). On by default; a bearer token is
	// needed either way. Read from the file at startup only.
	MCP bool `toml:"mcp"`
}

// Auth holds web authentication settings (docs/API.md, "Authentication").
type Auth struct {
	// Mode is "password" (default) or "none" (loopback listen only).
	Mode string `toml:"mode"`
	// SessionTTL is how long a login lasts.
	SessionTTL Duration `toml:"session_ttl"`
	// CookieSecure is "auto" (Secure when the request came in over TLS or base_url is https://),
	// "always" or "never".
	CookieSecure string `toml:"cookie_secure"`
	// LoginMaxFailures failed logins from one address within LoginWindow lock that address
	// out until the window has passed.
	LoginMaxFailures int      `toml:"login_max_failures"`
	LoginWindow      Duration `toml:"login_window"`
}

// Notify holds the notification settings (docs/DESIGN.md, "Notifications"). A channel
// with no URL is off; the On* switches choose which events are sent to every channel.
type Notify struct {
	OnAdded        bool `toml:"on_added"`
	OnCompleted    bool `toml:"on_completed"`
	OnStalled      bool `toml:"on_stalled"`
	OnFailed       bool `toml:"on_failed"`
	OnAttention    bool `toml:"on_attention"`
	OnGroupWait    bool `toml:"on_group_wait"`
	OnUnidentified bool `toml:"on_unidentified"`
	OnTokenExpiry  bool `toml:"on_token_expiry"`
	// OnApproval announces picks that wait in the approval queue (ntfy gets buttons to
	// approve or reject them when base_url is set).
	OnApproval bool `toml:"on_approval"`
	// OnDiskSpace announces that free space fell below min_free_space and that it recovered.
	OnDiskSpace bool `toml:"on_disk_space"`
	// OnProblem announces a run step or scheduled backup that started failing, and that it recovered.
	OnProblem bool `toml:"on_problem"`

	Ntfy    NotifyNtfy    `toml:"ntfy"`
	Discord NotifyDiscord `toml:"discord"`
	Webhook NotifyWebhook `toml:"webhook"`
}

// NotifyNtfy configures ntfy (https://ntfy.sh): URL is the topic URL, e.g.
// "https://ntfy.sh/my-topic".
type NotifyNtfy struct {
	URL       Secret `toml:"url"`
	URLFile   string `toml:"url_file"`
	Token     Secret `toml:"token"` // access token for a protected topic
	TokenFile string `toml:"token_file"`
}

// NotifyDiscord configures a Discord webhook.
type NotifyDiscord struct {
	URL     Secret `toml:"url"`
	URLFile string `toml:"url_file"`
}

// NotifyWebhook configures the generic JSON webhook (POST).
type NotifyWebhook struct {
	URL     Secret `toml:"url"`
	URLFile string `toml:"url_file"`
	// Token is sent as "Authorization: Bearer <token>" when set.
	Token     Secret `toml:"token"`
	TokenFile string `toml:"token_file"`
}

// AniList holds AniList settings.
type AniList struct {
	ClientID string `toml:"client_id"` // API client used by the web UI
	// ClientSecret is only needed for the authorization-code flow (base_url set); the pin flow does without.
	ClientSecret     Secret `toml:"client_secret"`
	ClientSecretFile string `toml:"client_secret_file"`
	Token            Secret `toml:"token"`
	TokenFile        string `toml:"token_file"`
	// Statuses are the list statuses whose series are monitored. The sync fetches every
	// status; a series in another one is stored with it, unmonitored.
	Statuses []string `toml:"statuses"`
}

// Household holds the rules for several list instances (two AniList accounts, AniList and
// MyAnimeList, ...) that feed one catalog.
type Household struct {
	// Progress combines the progress of the accounts that want a series: "min" (default)
	// skips an episode as watched only when every one of them has watched it, "max" as soon
	// as any one has.
	Progress string `toml:"progress"`
}

// QBittorrent holds qBittorrent Web API settings. URL, Username and the password can also be
// set in the web UI; an empty URL means no download client is configured yet.
type QBittorrent struct {
	URL          string       `toml:"url"`
	Username     string       `toml:"username"`
	Password     Secret       `toml:"password"`
	PasswordFile string       `toml:"password_file"`
	Category     string       `toml:"category"`
	PathMap      PathMappings `toml:"path_map"`
}

// ClientCategory is the default category of the download client: the [client] table's when
// there is one, else [qbittorrent]'s.
func (c *Config) ClientCategory() string {
	if c.Client != nil {
		s, _ := c.Client["category"].(string)
		return s
	}
	return c.QBittorrent.Category
}

// Nyaa holds nyaa.si settings.
type Nyaa struct {
	BaseURL     string   `toml:"base_url"`
	MinInterval Duration `toml:"min_interval"`
	Filter      int      `toml:"filter"`
}

// AnimeTosho holds the settings of the AnimeTosho fallback source, which the planner asks
// only when nyaa errors, is blocked or finds nothing for a backfill query.
type AnimeTosho struct {
	Enabled     bool     `toml:"enabled"`
	BaseURL     string   `toml:"base_url"`
	MinInterval Duration `toml:"min_interval"`
}

// Preferences holds release selection preferences.
type Preferences struct {
	Groups     []string `toml:"groups"`
	Resolution []string `toml:"resolution"`
}

// Planner holds search planner settings (DESIGN §4.2.3).
type Planner struct {
	// FeedInterval is how often the uploader and category feeds are polled.
	FeedInterval Duration `toml:"feed_interval"`
	// Category is the nyaa category searched, e.g. "1_2" (Anime - English-translated).
	Category string `toml:"category"`
}

// Dispatch holds download dispatcher settings (DESIGN §4.2.4).
type Dispatch struct {
	// StallTimeout is how long a download may stay without progress before it is removed
	// from the client so that the planner can pick another release.
	StallTimeout Duration `toml:"stall_timeout"`
}

// Schedule holds the intervals of the jobs `serve` runs (DESIGN §4.2.5). Feed polling
// runs every planner.feed_interval.
type Schedule struct {
	// AniListSync is how often the AniList list is synced into the catalog.
	AniListSync Duration `toml:"anilist_sync"`
	// Backfill is how often series with uncovered wanted episodes get targeted searches.
	Backfill Duration `toml:"backfill"`
	// Track is how often the download client is polled for finished and stalled downloads.
	Track Duration `toml:"track"`
}

// Backup configures the scheduled backups of `serve` (docs/DEPLOY.md, "Backup and restore").
// They are off by default; `mimamori backup` works either way.
type Backup struct {
	Enabled bool `toml:"enabled"`
	// Dir receives the backups; empty means data_dir/backups.
	Dir string `toml:"dir"`
	// Interval is the time between two backups.
	Interval Duration `toml:"interval"`
	// Keep is how many scheduled backups are kept; older ones are removed. Backups made by
	// hand with `mimamori backup` are never removed.
	Keep int `toml:"keep"`
	// IncludeSecrets also copies secret.key and the *_file secrets.
	IncludeSecrets bool `toml:"include_secrets"`
}

// Organise holds the optional post-download organise settings (docs/DESIGN.md §4.2.6).
type Organise struct {
	// Mode is "off" (default), "hardlink" (keeps seeding; needs the download folder and the
	// library on one file system), "copy" or "move".
	Mode string `toml:"mode"`
	// Template names the organised files, e.g. "{title} - S{season:02}E{episode:02} [{group}][{res}].{ext}".
	Template string `toml:"template"`
	// MoveRemoveTorrent lets mode "move" remove the torrent from the client (keeping its
	// files) so that nothing is left seeding from files that moved. Without it, move
	// refuses while the torrent is in the client.
	MoveRemoveTorrent bool `toml:"move_remove_torrent"`
	// Layout is "" (default, off) or LayoutJellyfin: new downloads go into the Jellyfin
	// library layout and finished files are renamed into it (docs/DESIGN.md §4.2.6).
	Layout string `toml:"layout"`
}

// LayoutJellyfin is the organise.layout value that turns the Jellyfin layout on.
const LayoutJellyfin = "jellyfin"

// PathMappings is a list of PathMapping; from the environment it is written
// as "local=remote,local2=remote2".
type PathMappings []PathMapping

// SetEnv implements envSetter.
func (p *PathMappings) SetEnv(v string) error {
	var out PathMappings
	for _, part := range splitList(v) {
		l, r, ok := strings.Cut(part, "=")
		if !ok {
			return fmt.Errorf("invalid path map entry %q (want local=remote)", part)
		}
		out = append(out, PathMapping{Local: strings.TrimSpace(l), Remote: strings.TrimSpace(r)})
	}
	*p = out
	return nil
}

// Defaults returns the configuration used when nothing is set.
func Defaults() Config {
	return Config{
		Listen:         "0.0.0.0:8085",
		FolderTemplate: "{title_romaji}",
		Mode:           ModeDryRun,
		AniList:        AniList{Statuses: []string{"CURRENT", "REPEATING", "PLANNING"}},
		QBittorrent:    QBittorrent{Category: "anime"},
		Nyaa: Nyaa{
			BaseURL:     "https://nyaa.si",
			MinInterval: Duration(3 * time.Second),
		},
		AnimeTosho: AnimeTosho{
			BaseURL:     "https://animetosho.org",
			MinInterval: Duration(5 * time.Second),
		},
		Preferences: Preferences{Resolution: []string{"1080p", "720p"}},
		Planner: Planner{
			FeedInterval: Duration(15 * time.Minute),
			Category:     "1_2",
		},
		Dispatch: Dispatch{StallTimeout: Duration(6 * time.Hour)},
		Schedule: Schedule{
			AniListSync: Duration(time.Hour),
			Backfill:    Duration(6 * time.Hour),
			Track:       Duration(time.Minute),
		},
		Organise: Organise{Mode: "off", Template: organise.DefaultTemplate},
		Notify: Notify{OnAdded: true, OnCompleted: true, OnStalled: true, OnFailed: true,
			OnAttention: true, OnUnidentified: true, OnTokenExpiry: true, OnApproval: true, OnDiskSpace: true, OnGroupWait: true, OnProblem: true},
		Approval: Approval{Expire: Duration(7 * 24 * time.Hour)},
		Upgrades: Upgrades{CutoffGroupRank: 1, SkipWatched: true},
		API:      API{MCP: true},
		Auth: Auth{
			Mode:             AuthPassword,
			SessionTTL:       Duration(7 * 24 * time.Hour),
			CookieSecure:     "auto",
			LoginMaxFailures: 5,
			LoginWindow:      Duration(15 * time.Minute),
		},
		Backup: Backup{Interval: Duration(24 * time.Hour), Keep: 7},
		Gates:  gates.Default(),
	}
}

// LookupFunc looks up an environment variable (os.LookupEnv-compatible).
type LookupFunc func(string) (string, bool)

// Load builds the effective configuration: defaults, then the TOML file at
// path (skipped when path is empty), then environment overrides, then secret
// files. It validates the result and reports every problem found.
func Load(path string, lookup LookupFunc) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	cfg := Defaults()
	var md *toml.MetaData
	if path != "" {
		m, err := cfg.readFile(path)
		if err != nil {
			return nil, err
		}
		md = &m
	}
	cfg.Path = path
	touched, err := applyEnv(&cfg, lookup)
	if err != nil {
		return nil, err
	}
	cfg.resolveDataDir(md != nil && md.IsDefined("data_dir"), touched["data_dir"], lookup, runtime.GOOS)
	// An override of one form of a secret replaces the other form from the file.
	for _, f := range secretFields {
		secret, file := f.get(&cfg)
		switch {
		case touched[f.key]:
			if file != nil {
				*file = ""
			}
		case touched[f.key+"_file"]:
			*secret = ""
		}
	}
	cfg.origins = secretOrigins(&cfg, touched, path)
	cfg.explicit, cfg.fromEnv = explicitSettings(md, touched), touched
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) readFile(path string) (toml.MetaData, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: config path is the operator's --config flag
	if err != nil {
		return toml.MetaData{}, fmt.Errorf("read config: %w", err)
	}
	md, err := toml.Decode(string(data), c)
	if err != nil {
		return md, fmt.Errorf("parse config %s: %w", path, err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		keys := make([]string, len(un))
		for i, k := range un {
			keys[i] = k.String()
		}
		return md, fmt.Errorf("config %s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	return md, nil
}

// IsNotExist reports whether err means the config file is missing.
func IsNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// Redacted renders the effective configuration as TOML. Secrets are masked.
func (c *Config) Redacted() (string, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Origin says where the configuration took a secret from.
type Origin struct {
	// Kind is OriginEnv, OriginFile or OriginConfig; empty when the configuration does not set the secret.
	Kind string
	// Ref names the environment variable, the file or the config file. Never the value.
	Ref string
}

// Origin kinds.
const (
	OriginEnv    = "env"    // an MIMAMORI_* environment variable
	OriginFile   = "file"   // a *_file key
	OriginConfig = "config" // the value itself in the config file
	OriginStore  = "store"  // the encrypted secret store of the web UI (WithSecrets)
)

// secretField names a secret of the configuration and its optional *_file key.
type secretField struct {
	key string
	get func(c *Config) (value *Secret, file *string)
}

var secretFields = []secretField{
	{"anilist.token", func(c *Config) (*Secret, *string) { return &c.AniList.Token, &c.AniList.TokenFile }},
	{"anilist.client_secret", func(c *Config) (*Secret, *string) { return &c.AniList.ClientSecret, &c.AniList.ClientSecretFile }},
	{"qbittorrent.password", func(c *Config) (*Secret, *string) { return &c.QBittorrent.Password, &c.QBittorrent.PasswordFile }},
	{"notify.ntfy.url", func(c *Config) (*Secret, *string) { return &c.Notify.Ntfy.URL, &c.Notify.Ntfy.URLFile }},
	{"notify.ntfy.token", func(c *Config) (*Secret, *string) { return &c.Notify.Ntfy.Token, &c.Notify.Ntfy.TokenFile }},
	{"notify.discord.url", func(c *Config) (*Secret, *string) { return &c.Notify.Discord.URL, &c.Notify.Discord.URLFile }},
	{"notify.webhook.url", func(c *Config) (*Secret, *string) { return &c.Notify.Webhook.URL, &c.Notify.Webhook.URLFile }},
	{"notify.webhook.token", func(c *Config) (*Secret, *string) { return &c.Notify.Webhook.Token, &c.Notify.Webhook.TokenFile }},
}

func lookupSecret(key string) (secretField, bool) {
	for _, f := range secretFields {
		if f.key == key {
			return f, true
		}
	}
	return secretField{}, false
}

// SecretKeys returns the dotted keys of every secret of the configuration.
func SecretKeys() []string {
	out := make([]string, len(secretFields))
	for i, f := range secretFields {
		out[i] = f.key
	}
	return out
}

// EnvName returns the environment variable that sets a dotted key.
func EnvName(key string) string {
	return EnvPrefix + "_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// secretOrigins works out where each secret came from, before the files are read.
func secretOrigins(c *Config, touched map[string]bool, path string) map[string]Origin {
	var out map[string]Origin
	for _, f := range secretFields {
		secret, file := f.get(c)
		var o Origin
		switch {
		case touched[f.key] && *secret != "":
			o = Origin{OriginEnv, EnvName(f.key)}
		case file != nil && *file != "":
			o = Origin{OriginFile, *file}
		case *secret != "":
			o = Origin{OriginConfig, path}
		default:
			continue
		}
		if out == nil {
			out = map[string]Origin{}
		}
		out[f.key] = o
	}
	return out
}

// SecretValue returns the secret the configuration sets under key and where it came from;
// an empty value and Origin when the configuration does not set it (or key is unknown).
func (c *Config) SecretValue(key string) (Secret, Origin) {
	f, ok := lookupSecret(key)
	if !ok {
		return "", Origin{}
	}
	v, _ := f.get(c)
	if *v == "" {
		return "", Origin{}
	}
	o, ok := c.origins[key]
	if !ok {
		o = Origin{Kind: OriginConfig}
	}
	return *v, o
}

// WithSecrets returns a copy of c with the given secrets set from the secret store (their
// origin is OriginStore). Unknown keys are ignored.
func (c *Config) WithSecrets(values map[string]Secret) *Config {
	cp := *c
	cp.origins = make(map[string]Origin, len(c.origins)+len(values))
	for k, o := range c.origins {
		cp.origins[k] = o
	}
	for k, v := range values {
		if f, ok := lookupSecret(k); ok {
			dst, _ := f.get(&cp)
			*dst = v
			cp.origins[k] = Origin{Kind: OriginStore}
		}
	}
	return &cp
}

// SecretFiles returns the files named by the *_file keys of the configuration.
func (c *Config) SecretFiles() []string {
	var out []string
	for _, f := range secretFields {
		if _, file := f.get(c); file != nil && *file != "" {
			out = append(out, *file)
		}
	}
	return out
}

// secretWords mark a key as a secret wherever it sits: the key is one of them or ends in
// "_" plus one of them (api_key, proxy_password, client_secret). Adapters declare their
// credentials in packages this one cannot import, so the rule is by name and errs towards
// blanking; TestStripSecretsCoversEveryCredential (internal/adapters) checks that it covers
// every declared credential.
var secretWords = []string{"password", "token", "secret", "key"}

// instanceSections are the tables of adapter instances. An instance's client_id is a
// credential (MyAnimeList); [anilist].client_id is not.
var instanceSections = []string{"client", "sources", "metadata", "lists", "media_servers"}

// isSecretPath reports whether the key at path (table names, then the key) holds a secret.
// The keys of secretFields are secret by their full path; their last element (except the
// generic "url") and the secretWords names are secret anywhere, also in [[...]] arrays.
func isSecretPath(path []string) bool {
	full := strings.Join(path, ".")
	leaf := path[len(path)-1]
	for _, w := range secretWords {
		if leaf == w || strings.HasSuffix(leaf, "_"+w) {
			return true
		}
	}
	if leaf == "client_id" && slices.Contains(instanceSections, path[0]) {
		return true
	}
	for _, f := range secretFields {
		if f.key == full || (leaf != "url" && strings.HasSuffix(f.key, "."+leaf)) {
			return true
		}
	}
	return false
}

// stripValue blanks the secrets below v (a decoded table or array) and drops *_file keys of
// secrets.
func stripValue(v any, path []string) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			p := append(slices.Clone(path), k)
			switch c := child.(type) {
			case map[string]any, []map[string]any, []any:
				stripValue(c, p)
			default:
				if base, ok := strings.CutSuffix(k, "_file"); ok && isSecretPath(append(slices.Clone(path), base)) {
					delete(t, k)
				} else if isSecretPath(p) {
					t[k] = ""
				}
			}
		}
	case []map[string]any:
		for _, m := range t {
			stripValue(m, path)
		}
	case []any:
		for _, e := range t {
			stripValue(e, path)
		}
	}
}

// StripSecrets blanks the secrets of a config file's text (a backup that must not carry
// credentials) and drops the *_file keys of secrets. It decodes the TOML and encodes it
// again, so tables, [[...]] arrays and inline tables are all covered; comments are lost.
func StripSecrets(text string) (string, error) {
	m := map[string]any{}
	if _, err := toml.Decode(text, &m); err != nil {
		return "", fmt.Errorf("config: strip secrets: %w", err)
	}
	stripValue(m, nil)
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(m); err != nil {
		return "", fmt.Errorf("config: strip secrets: %w", err)
	}
	return buf.String(), nil
}
