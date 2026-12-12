// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func env(m map[string]string) LookupFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// minimal returns a TOML body with only the required keys. Top-level keys
// must come before any table, so callers append further tables after it.
func minimal(lib string) string {
	return fmt.Sprintf("library_root = %q\n[qbittorrent]\nurl = \"http://qbit:8080\"\n", filepath.ToSlash(lib))
}

func TestDefaults(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, "c.toml", minimal(dir)), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DryRun() {
		t.Error("dry_run must default to true")
	}
	if cfg.Nyaa.MinInterval.Std() != 3*time.Second || cfg.Nyaa.BaseURL != "https://nyaa.si" {
		t.Errorf("nyaa defaults: %+v", cfg.Nyaa)
	}
	if a := cfg.AnimeTosho; a.Enabled || a.MinInterval.Std() != 5*time.Second || a.BaseURL != "https://animetosho.org" {
		t.Errorf("animetosho defaults: %+v", a)
	}
	if cfg.QBittorrent.Category != "anime" || cfg.Listen != "0.0.0.0:8085" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if p := cfg.Planner; p.FeedInterval.Std() != 15*time.Minute || p.Category != "1_2" {
		t.Errorf("planner defaults: %+v", p)
	}
	if d := cfg.Dispatch; d.StallTimeout.Std() != 6*time.Hour {
		t.Errorf("dispatch defaults: %+v", d)
	}
	if s := cfg.Schedule; s.AniListSync.Std() != time.Hour || s.Backfill.Std() != 6*time.Hour || s.Track.Std() != time.Minute {
		t.Errorf("schedule defaults: %+v", s)
	}
}

func TestEnvOnlyNoFile(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load("", env(map[string]string{
		"MIMAMORI_LIBRARY_ROOT":         dir,
		"MIMAMORI_QBITTORRENT_URL":      "http://q:1",
		"MIMAMORI_MODE":                 "auto",
		"MIMAMORI_PREFERENCES_GROUPS":   "A, B,,C",
		"MIMAMORI_QBITTORRENT_PATH_MAP": "/a=/b,/c=/d",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DryRun() || len(cfg.Preferences.Groups) != 3 || len(cfg.QBittorrent.PathMap) != 2 {
		t.Errorf("env not applied: %+v", cfg)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	body := minimal(dir) + "[nyaa]\nmin_interval = \"3s\"\nfilter = 1\n"
	cfg, err := Load(write(t, dir, "c.toml", body), env(map[string]string{
		"MIMAMORI_NYAA_MIN_INTERVAL":  "10s",
		"MIMAMORI_NYAA_FILTER":        "2",
		"MIMAMORI_ANIMETOSHO_ENABLED": "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Nyaa.MinInterval.Std() != 10*time.Second || cfg.Nyaa.Filter != 2 {
		t.Errorf("env should win: %+v", cfg.Nyaa)
	}
	if !cfg.AnimeTosho.Enabled {
		t.Error("MIMAMORI_ANIMETOSHO_ENABLED should enable the fallback")
	}
}

func TestSecrets(t *testing.T) {
	dir := t.TempDir()
	pass := write(t, dir, "pass", "hunter2\n")
	body := minimal(dir) + fmt.Sprintf("password_file = %q\n", filepath.ToSlash(pass))

	t.Run("file", func(t *testing.T) {
		cfg, err := Load(write(t, dir, "c.toml", body), env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.QBittorrent.Password.Reveal() != "hunter2" {
			t.Errorf("password = %q", cfg.QBittorrent.Password.Reveal())
		}
	})
	t.Run("env value replaces file", func(t *testing.T) {
		cfg, err := Load(write(t, dir, "c.toml", body), env(map[string]string{"MIMAMORI_QBITTORRENT_PASSWORD": "fromenv"}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.QBittorrent.Password.Reveal() != "fromenv" {
			t.Errorf("password = %q", cfg.QBittorrent.Password.Reveal())
		}
	})
	t.Run("env file path", func(t *testing.T) {
		other := write(t, dir, "other", "second")
		cfg, err := Load(write(t, dir, "c.toml", body), env(map[string]string{"MIMAMORI_QBITTORRENT_PASSWORD_FILE": other}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.QBittorrent.Password.Reveal() != "second" {
			t.Errorf("password = %q", cfg.QBittorrent.Password.Reveal())
		}
	})
	t.Run("both in file", func(t *testing.T) {
		b := body + "password = \"x\"\n"
		if _, err := Load(write(t, dir, "c.toml", b), env(nil)); err == nil || !strings.Contains(err.Error(), "not both") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("empty file", func(t *testing.T) {
		empty := write(t, dir, "empty", "\n")
		b := minimal(dir) + fmt.Sprintf("password_file = %q\n", filepath.ToSlash(empty))
		if _, err := Load(write(t, dir, "c.toml", b), env(nil)); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("err = %v", err)
		}
	})
}

// Each secret remembers where it came from; the reference never holds the value.
func TestSecretOrigins(t *testing.T) {
	dir := t.TempDir()
	pass := write(t, dir, "pass", "hunter2\n")
	cfgPath := write(t, dir, "c.toml", minimal(dir)+fmt.Sprintf("password_file = %q\n", filepath.ToSlash(pass))+
		"[notify.discord]\nurl = \"https://discord.example/hook\"\n")
	cfg, err := Load(cfgPath, env(map[string]string{"MIMAMORI_NOTIFY_NTFY_TOKEN": "tk"}))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]Origin{
		"qbittorrent.password": {OriginFile, filepath.ToSlash(pass)},
		"notify.ntfy.token":    {OriginEnv, "MIMAMORI_NOTIFY_NTFY_TOKEN"},
		"notify.discord.url":   {OriginConfig, cfgPath},
		"anilist.token":        {},
		"no.such.key":          {},
	} {
		v, o := cfg.SecretValue(key)
		if o != want {
			t.Errorf("%s: origin %+v, want %+v", key, o, want)
		}
		if (o.Kind == "") != (v == "") {
			t.Errorf("%s: value set = %v with origin %+v", key, v != "", o)
		}
	}
	filled := cfg.WithSecrets(map[string]Secret{"anilist.token": "stored"})
	if v, o := filled.SecretValue("anilist.token"); v != "stored" || o.Kind != OriginStore {
		t.Errorf("filled token: %q %+v", v.Reveal(), o)
	}
	if _, o := cfg.SecretValue("anilist.token"); o.Kind != "" {
		t.Errorf("WithSecrets changed the original: %+v", o)
	}
	if len(SecretKeys()) != 8 {
		t.Errorf("SecretKeys = %v", SecretKeys())
	}
}

// qBittorrent can be set up in the web UI later, so the URL is optional.
func TestQBittorrentURLOptional(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, "c.toml", fmt.Sprintf("library_root = %q\n", filepath.ToSlash(dir))), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QBittorrent.URL != "" {
		t.Errorf("url = %q", cfg.QBittorrent.URL)
	}
}

func TestRedaction(t *testing.T) {
	dir := t.TempDir()
	body := minimal(dir) + "password = \"s3cret-pw\"\n[anilist]\ntoken = \"s3cret-tok\"\n"
	cfg, err := Load(write(t, dir, "c.toml", body), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	out, err := cfg.Redacted()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"s3cret-pw", "s3cret-tok"} {
		if strings.Contains(out, s) {
			t.Errorf("redacted output leaks %q:\n%s", s, out)
		}
		if strings.Contains(fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg), s) {
			t.Errorf("fmt output leaks %q", s)
		}
	}
	if !strings.Contains(out, "<redacted>") {
		t.Errorf("expected redaction marker:\n%s", out)
	}
}

func TestValidationErrors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, body string
		env        map[string]string
		want       string
	}{
		{"relative library_root", "library_root = \"rel\"\n[qbittorrent]\nurl = \"http://q:1\"\n", nil, "must be an absolute path"},
		{"nonexistent library_root", "library_root = \"/definitely/not/here\"\n[qbittorrent]\nurl = \"http://q:1\"\n", nil, "not an existing directory"},
		{"bad qbit url", fmt.Sprintf("library_root = %q\n[qbittorrent]\nurl = \"qbit:8080\"\n", filepath.ToSlash(dir)), nil, "http(s) URL"},
		{"bad listen", minimal(dir), map[string]string{"MIMAMORI_LISTEN": "nope"}, "listen:"},
		{"bad duration", minimal(dir) + "[nyaa]\nmin_interval = \"soon\"\n", nil, "invalid duration"},
		{"bad env duration", minimal(dir), map[string]string{"MIMAMORI_NYAA_MIN_INTERVAL": "x"}, "MIMAMORI_NYAA_MIN_INTERVAL"},
		{"bad animetosho url", minimal(dir) + "[animetosho]\nbase_url = \"ftp://x\"\n", nil, "animetosho.base_url"},
		{"bad filter", minimal(dir) + "[nyaa]\nfilter = 7\n", nil, "nyaa.filter"},
		{"bad status", minimal(dir) + "[anilist]\nstatuses = [\"WATCHING\"]\n", nil, "unknown status"},
		{"malformed path_map", minimal(dir), map[string]string{"MIMAMORI_QBITTORRENT_PATH_MAP": "/a"}, "want local=remote"},
		{"relative path_map", minimal(dir) + "[[qbittorrent.path_map]]\nlocal = \"a\"\nremote = \"/b\"\n", nil, "path_map[0].local"},
		{"relative path_map remote", minimal(dir) + fmt.Sprintf("[[qbittorrent.path_map]]\nlocal = %q\nremote = \"b\"\n", filepath.ToSlash(dir)), nil, "path_map[0].remote"},
		{"drive-relative path_map remote", minimal(dir) + fmt.Sprintf("[[qbittorrent.path_map]]\nlocal = %q\nremote = 'Z:Anime'\n", filepath.ToSlash(dir)), nil, "path_map[0].remote"},
		{"missing secret file", minimal(dir) + "password_file = \"/no/such/file\"\n", nil, "password_file"},
		{"bad schedule", minimal(dir), map[string]string{"MIMAMORI_SCHEDULE_TRACK": "0s"}, "schedule.track: must be at least 1s"},
		{"relative download_dir", minimal(dir), map[string]string{"MIMAMORI_DOWNLOAD_DIR": "tmp"}, "download_dir: must be an absolute path"},
		{"download_dir in library", minimal(dir), map[string]string{"MIMAMORI_DOWNLOAD_DIR": filepath.ToSlash(dir) + "/incoming"}, "must be outside library_root"},
		{"bad household progress", minimal(dir) + "[household]\nprogress = \"avg\"\n", nil, "household.progress"},
		{"unknown key", minimal(dir) + "bogus = 1\n", nil, "unknown keys"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(write(t, dir, "c.toml", tt.body), env(tt.env))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

// planner.category is a nyaa category such as "1_2".
func TestPlannerCategoryValidation(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		cat string
		ok  bool
	}{{"1_2", true}, {"0_0", true}, {"anime", false}, {"1-2", false}, {"", false}} {
		_, err := Load(write(t, dir, "c.toml", minimal(dir)+fmt.Sprintf("[planner]\ncategory = %q\n", c.cat)), env(nil))
		if c.ok && err != nil {
			t.Errorf("%q: %v", c.cat, err)
		}
		if !c.ok && (err == nil || !strings.Contains(err.Error(), fmt.Sprintf("planner.category: %q is not a nyaa category", c.cat))) {
			t.Errorf("%q: err = %v", c.cat, err)
		}
	}
}

// folder_template takes only the placeholders library.FolderName fills.
func TestFolderTemplateValidation(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		tmpl, bad string
	}{{"{title_romaji}", ""}, {"{title} ({year})", ""}, {"{id}", ""}, {"{name}", "{name}"}, {"{title} {x}", "{x}"}} {
		_, err := Load(write(t, dir, "c.toml", fmt.Sprintf("folder_template = %q\n", c.tmpl)+minimal(dir)), env(nil))
		if c.bad == "" && err != nil {
			t.Errorf("%q: %v", c.tmpl, err)
		}
		if c.bad != "" && (err == nil || !strings.Contains(err.Error(), "folder_template: unknown placeholder "+c.bad+" (use {title_romaji}")) {
			t.Errorf("%q: err = %v", c.tmpl, err)
		}
	}
}

// archive_root: optional, absolute, and apart from library_root and download_dir.
func TestArchiveRootValidation(t *testing.T) {
	base := t.TempDir()
	lib := filepath.ToSlash(filepath.Join(base, "anime"))
	dl := filepath.ToSlash(filepath.Join(base, "downloads"))
	for _, d := range []string{lib, dl} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	body := func(extra string) string { return extra + minimal(lib) }
	top := func(archive string) string { return fmt.Sprintf("archive_root = %q\n", archive) }
	withDL := func(archive string) string {
		return fmt.Sprintf("download_dir = %q\narchive_root = %q\n", dl, archive)
	}
	tests := []struct {
		name, body, want string // want "": valid
	}{
		{"empty", body(""), ""},
		{"empty explicit", body(top("")), ""},
		{"sibling of library_root", body(top(base + "/archive")), ""},
		{"sibling with download_dir", body(withDL(base + "/archive")), ""},
		{"relative", body(top("archive")), `archive_root: must be an absolute path, got "archive"`},
		{"inside library_root", body(top(lib + "/archive")), "archive_root: \"" + lib + "/archive\" must be outside library_root"},
		{"equal to library_root", body(top(lib)), "must be outside library_root"},
		{"contains library_root", body(top(base)), "archive_root: \"" + base + "\" must not contain library_root \"" + lib + "\""},
		{"inside download_dir", body(withDL(dl + "/archive")), "must be outside download_dir \"" + dl + "\""},
		{"contains download_dir", body(fmt.Sprintf("download_dir = %q\narchive_root = %q\n", base+"/x/downloads", base+"/x")), "must not contain download_dir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(write(t, base, "c.toml", tt.body), env(nil))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want containing %q (cfg %+v)", err, tt.want, cfg)
			}
		})
	}
}

func TestIsAbsRemote(t *testing.T) {
	for p, want := range map[string]bool{
		"/downloads/anime":  true,
		"//nas/share/anime": true,
		`\\nas\share\anime`: true,
		`Z:\Anime`:          true,
		"z:/Anime":          true,
		`D:\`:               true,
		`Z:Anime`:           false,
		"Z:":                false,
		`\\`:                false,
		"anime":             false,
		`Anime\Show`:        false,
		"":                  false,
		"1:/not-a-drive":    false,
		`\single-backslash`: false,
	} {
		if got := isAbsRemote(p); got != want {
			t.Errorf("isAbsRemote(%q) = %v, want %v", p, got, want)
		}
	}
}

// A Windows qBittorrent sees the library under a drive letter; the remote side of the
// mapping must be accepted (TOML literal strings keep the backslash as is).
func TestWindowsRemotePathMap(t *testing.T) {
	dir := t.TempDir()
	body := minimal(dir) + fmt.Sprintf("path_map = [{ local = %q, remote = 'Z:\\Anime' }]\n", filepath.ToSlash(dir))
	cfg, err := Load(write(t, dir, "c.toml", body), env(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.QBittorrent.PathMap[0].Remote; got != `Z:\Anime` {
		t.Errorf("remote = %q", got)
	}
}

func TestMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.toml"), env(nil))
	if !IsNotExist(err) {
		t.Errorf("err = %v, want not-exist", err)
	}
}

func TestExampleConfigParses(t *testing.T) {
	var c Config
	if _, err := c.readFile(filepath.Join("..", "..", "config.example.toml")); err != nil {
		t.Fatal(err)
	}
}

func TestAuthValidation(t *testing.T) {
	loadCfg := func(toml string) (*Config, error) {
		dir := t.TempDir()
		p := filepath.Join(dir, "c.toml")
		body := "library_root = \"" + filepath.ToSlash(dir) + "\"\n[qbittorrent]\nurl = \"http://q:8080\"\n" + toml
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p, func(string) (string, bool) { return "", false })
	}
	load := func(toml string) error {
		_, err := loadCfg(toml)
		return err
	}
	if err := load(""); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if c := Defaults(); c.Auth.Mode != AuthPassword {
		t.Errorf("default mode %q", c.Auth.Mode)
	}
	for _, bad := range []string{
		"[auth]\nmode = \"magic\"",
		"[auth]\ncookie_secure = \"sometimes\"",
		"[auth]\nlogin_max_failures = 0",
	} {
		if err := load(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestOrganiseConfig(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, "c.toml", minimal(dir)), env(nil))
	if err != nil || cfg.Organise.Mode != "off" || !strings.Contains(cfg.Organise.Template, "{episode:02}") {
		t.Fatalf("defaults: %v %+v", err, cfg.Organise)
	}
	body := minimal(dir) + "[organise]\nmode = \"hardlink\"\ntemplate = \"{title} - {ep:02}.{ext}\"\n"
	if cfg, err = Load(write(t, dir, "c.toml", body), env(nil)); err != nil || cfg.Organise.Mode != "hardlink" {
		t.Errorf("hardlink: %v %+v", err, cfg.Organise)
	}
	cfg, err = Load(write(t, dir, "c.toml", minimal(dir)), env(map[string]string{"MIMAMORI_ORGANISE_MODE": "copy"}))
	if err != nil || cfg.Organise.Mode != "copy" {
		t.Errorf("env override: %v %+v", err, cfg.Organise)
	}
	for _, bad := range []string{"mode = \"link\"", "template = \"{title}.{ext}\"", "template = \"a/{ep}.{ext}\""} {
		_, err := Load(write(t, dir, "c.toml", minimal(dir)+"[organise]\n"+bad+"\n"), env(nil))
		if err == nil || !strings.Contains(err.Error(), "organise.") {
			t.Errorf("%s: error %v", bad, err)
		}
	}
}

func TestOrganiseLayoutConfig(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, "c.toml", minimal(dir)), env(nil))
	if err != nil || cfg.Organise.Layout != "" {
		t.Fatalf("default: %v %q", err, cfg.Organise.Layout)
	}
	cfg, err = Load(write(t, dir, "c.toml", minimal(dir)+"[organise]\nlayout = \"jellyfin\"\n"), env(nil))
	if err != nil || cfg.Organise.Layout != LayoutJellyfin {
		t.Errorf("jellyfin: %v %q", err, cfg.Organise.Layout)
	}
	_, err = Load(write(t, dir, "c.toml", minimal(dir)+"[organise]\nlayout = \"plex\"\n"), env(nil))
	if err == nil || !strings.Contains(err.Error(), "organise.layout") || !strings.Contains(err.Error(), "jellyfin") {
		t.Errorf("plex: error %v", err)
	}
}

func TestGatesConfig(t *testing.T) {
	dir := t.TempDir()
	body := minimal(dir) + "[gates.list_progress]\nenabled = true\n[gates.look_ahead]\nenabled = true\nmax = 2\n"
	cfg, err := Load(write(t, dir, "c.toml", body), env(map[string]string{"MIMAMORI_GATES_AIR_DATE_DAYS": "7"}))
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Gates
	if !g.ListProgress.Enabled || !g.LookAhead.Enabled || g.LookAhead.Max != 2 || g.AirDate.Days != 7 ||
		g.Chain()[0] != "ledger" || g.Chain()[len(g.Chain())-1] != "look_ahead" {
		t.Errorf("gates %+v", g)
	}
	// The example file is the defaults.
	var ex Config
	ex.Gates = Defaults().Gates
	if _, err := ex.readFile(filepath.Join("..", "..", "config.example.toml")); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ex.Gates) != fmt.Sprint(Defaults().Gates) {
		t.Errorf("example gates %+v, defaults %+v", ex.Gates, Defaults().Gates)
	}
	_, err = Load(write(t, dir, "bad.toml", minimal(dir)+"[gates.look_ahead]\nenabled = true\nmax = 0\n"), env(nil))
	if err == nil || !strings.Contains(err.Error(), "gates.look_ahead.max") {
		t.Errorf("invalid gates: %v", err)
	}
}

func TestModeAndRemovedDryRun(t *testing.T) {
	dir := t.TempDir()
	load := func(extra string, e map[string]string) (*Config, error) {
		return Load(write(t, dir, "c.toml", extra+minimal(dir)), env(e))
	}
	// Nothing set: the safe default, dry run.
	cfg, err := load("", nil)
	if err != nil || cfg.EffectiveMode() != ModeDryRun || !cfg.DryRun() {
		t.Fatalf("default: %v mode %q dry %v", err, cfg.EffectiveMode(), cfg.DryRun())
	}
	// The removed dry_run switch is an unknown key; mode decides.
	if _, err = load("dry_run = false\n", nil); err == nil || !strings.Contains(err.Error(), "dry_run") {
		t.Fatalf("dry_run=false: %v, want an unknown key", err)
	}
	// DryRun follows the mode ("the client is never contacted").
	for mode, dry := range map[string]bool{ModeDryRun: true, ModeApprove: false, ModeAuto: false} {
		cfg, err = load("mode = \""+mode+"\"\n", nil)
		if err != nil || cfg.EffectiveMode() != mode || cfg.DryRun() != dry {
			t.Errorf("mode %s: %v effective %q dry %v", mode, err, cfg.EffectiveMode(), cfg.DryRun())
		}
	}
	cfg, err = load("", map[string]string{"MIMAMORI_MODE": "approve"})
	if err != nil || cfg.EffectiveMode() != ModeApprove || cfg.DryRun() {
		t.Errorf("env: %v %q", err, cfg.EffectiveMode())
	}
	if _, err = load("mode = \"yolo\"\n", nil); err == nil || !strings.Contains(err.Error(), "mode") {
		t.Errorf("bad mode: %v", err)
	}
	cfg, err = Load(write(t, dir, "d.toml", minimal(dir)+"[approval]\nexpire = \"36h\"\n"), env(nil))
	if err != nil || cfg.Approval.Expire.Std() != 36*time.Hour {
		t.Errorf("expire: %v %v", err, cfg.Approval.Expire)
	}
	if _, err = Load(write(t, dir, "e.toml", minimal(dir)+"[approval]\nexpire = \"0s\"\n"), env(nil)); err == nil ||
		!strings.Contains(err.Error(), "approval.expire") {
		t.Errorf("zero expire: %v", err)
	}
}

func TestSourcesTables(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := minimal(dir) + "[[sources]]\ntype = \"subsplease\"\nresolution = \"720\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Sources) != 1 || cfg.Sources[0]["type"] != "subsplease" || cfg.Sources[0]["resolution"] != "720" {
		t.Fatalf("sources = %v", cfg.Sources)
	}
	if _, err := cfg.Redacted(); err != nil {
		t.Fatal(err)
	}
}

func TestListsTables(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := minimal(dir) + "[[lists]]\ntype = \"stublist\"\nstatuses = [\"CURRENT\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Lists) != 1 || cfg.Lists[0]["type"] != "stublist" {
		t.Fatalf("lists = %v", cfg.Lists)
	}
	if _, err := cfg.Redacted(); err != nil {
		t.Fatal(err)
	}
}

func TestStripSecrets(t *testing.T) {
	in := `listen = "x"
[anilist]
client_id = "1"
token = "t"
token_file = "/f"
[qbittorrent]
url = "http://q"
password = "p"
[notify]
on_added = true
ntfy = { url = "https://ntfy.sh/secret", token = "tk" }
[notify.discord]
url = "https://discord.com/api/webhooks/1/x"
[[sources]]
url = "http://torznab"
api_key = "k"
api_key_file = "/k"
[[qbittorrent.path_map]]
local = "/a"
[client]
type = "embedded"
proxy = "socks5://u@10.0.0.1:1080"
proxy_password = "inline-pp"
proxy_password_file = "/pp"
[[lists]]
type = "myanimelist"
client_id = "inline-cid"
refresh_token = "inline-rt"
signing_key = "inline-sk"
`
	got, err := StripSecrets(in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if _, err := toml.Decode(got, &m); err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	src := m["sources"].([]map[string]any)[0]
	ntfy := m["notify"].(map[string]any)["ntfy"].(map[string]any)
	disc := m["notify"].(map[string]any)["discord"].(map[string]any)
	al := m["anilist"].(map[string]any)
	switch {
	case src["url"] != "http://torznab", src["api_key"] != "", src["api_key_file"] != nil:
		t.Errorf("source = %v", src)
	case ntfy["url"] != "", ntfy["token"] != "", disc["url"] != "":
		t.Errorf("notify = %v %v", ntfy, disc)
	case al["token"] != "", al["token_file"] != nil, al["client_id"] != "1":
		t.Errorf("anilist = %v", al)
	case m["qbittorrent"].(map[string]any)["url"] != "http://q", m["qbittorrent"].(map[string]any)["password"] != "":
		t.Errorf("qbittorrent = %v", m["qbittorrent"])
	}
	// Adapter credentials set inline in an instance table (never used, but in the file).
	cl := m["client"].(map[string]any)
	if cl["proxy_password"] != "" || cl["proxy_password_file"] != nil || cl["proxy"] != "socks5://u@10.0.0.1:1080" || cl["type"] != "embedded" {
		t.Errorf("client = %v", cl)
	}
	if strings.Contains(got, "inline-") {
		t.Errorf("inline credential left:\n%s", got)
	}
	if strings.Contains(got, "secret") || strings.Contains(got, "webhooks") {
		t.Errorf("secret left:\n%s", got)
	}
	if _, err := StripSecrets("not [ toml"); err == nil {
		t.Error("invalid TOML accepted")
	}
}

// Keys that are not options are unknown keys: Load fails and names the key.
func TestNonOptionsAreUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, body, key string }{
		{"internal tier", "[planner]\nquery_budget = 30\n", "planner.query_budget"},
		{"media_server gate", "[gates.media_server]\nenabled = true\n", "gates.media_server"},
		{"media_servers table", "[media_servers.home]\nurl = \"http://j:8096\"\n", "media_servers"},
	} {
		_, err := Load(write(t, dir, "c.toml", minimal(dir)+tc.body), env(nil))
		// A media_servers table is not the array of tables Load expects: the parse error names it.
		if err == nil || !strings.Contains(err.Error(), tc.key) || (tc.key != "media_servers" && !strings.Contains(err.Error(), "unknown keys")) {
			t.Errorf("%s: err = %v, want an error naming %s", tc.name, err, tc.key)
		}
	}
}
