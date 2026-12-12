// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/doctor"
	"github.com/Pnakoryn/mimamori/internal/organise"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// The System page's intervals form. What it edits is stored in the database
// (internal/settings); "reset" goes back to the built-in defaults. Every run and every
// scheduler tick reads the stored values again, so a save applies at once. The grace period
// and the stall timeout are on What to download (ui_downloads.go).

// settingsForm is the intervals form as text, so that a rejected submission shows what was typed.
type settingsForm struct {
	AniListSync, FeedPoll, Backfill, Track string
}

// advancedKeys are the settings of the form, in the order of settingsForm.fields.
var advancedKeys = []string{"schedule.anilist_sync", "planner.feed_interval", "schedule.backfill", "schedule.track"}

func formFrom(c *config.Config) settingsForm {
	return settingsForm{
		AniListSync: c.FormatSettingHuman("schedule.anilist_sync"), FeedPoll: c.FormatSettingHuman("planner.feed_interval"),
		Backfill: c.FormatSettingHuman("schedule.backfill"), Track: c.FormatSettingHuman("schedule.track"),
	}
}

// settingsFieldKeys maps the prefix of an error message (a setting key) to the input it belongs to.
var settingsFieldKeys = map[string]string{
	"schedule.anilist_sync": "anilist_sync", "planner.feed_interval": "feed_interval",
	"schedule.backfill": "backfill", "schedule.track": "track",
}

// fields are the settings of the form by key.
func (f settingsForm) fields() map[string]string {
	return map[string]string{"schedule.anilist_sync": f.AniListSync, "planner.feed_interval": f.FeedPoll,
		"schedule.backfill": f.Backfill, "schedule.track": f.Track}
}

type settingsPageData struct {
	Form   settingsForm
	DryRun bool
	// Mode is the run mode in force.
	Mode       string
	Pending    int  // picks waiting for approval
	Overridden bool // some setting of the form is stored
	Base       baseURLView
	// Backup is the scheduled backup card; Backups the "Back up now" form and the list of
	// backups below it.
	Backup  backupForm
	Backups backupsView
	// Password is the "Change password" card, shown in auth mode password only.
	Password passwordView
	// Tokens is the list of API tokens (name, scope, created, last used) for the Advanced page.
	// The token value and hash are never included.
	Tokens []api.TokenListItem
	// TokenActions is each token's latest audit entry, by token name.
	TokenActions map[string]store.AuditEntry
	// Created is the value of a just-created token, shown exactly once on the create
	// response; it is empty on every other render.
	Created string
	// TokenName and TokenErrs are the typed name and the errors of a refused create form.
	TokenName string
	TokenErrs formErrs
	// Server is the Server card (restart button, data_dir).
	Server serverView
	// Login is the Login card (auth.session_ttl and the login limits); Agent the /mcp switch
	// of the tokens card; Audit the latest changes of the stored credentials.
	Login loginForm
	// LoginOn is the "Require a login" form of the Login card, shown in auth mode none only.
	LoginOn passwordView
	Agent   agentForm
	Audit   []store.SecretAudit
	// Errs are the errors of a refused save of the tuning form, by field name.
	Errs formErrs
}

func (s *Server) settingsData(r *http.Request) (settingsPageData, error) {
	ctx := r.Context()
	stored, err := settings.Stored(ctx, s.o.Store, advancedKeys...)
	if err != nil {
		return settingsPageData{}, err
	}
	eff := s.effective(ctx)
	base, baseSrc, suggest, err := s.baseURLState(r)
	if err != nil {
		return settingsPageData{}, err
	}
	pending, err := s.o.Store.CountPendingApprovals(ctx)
	if err != nil {
		return settingsPageData{}, err
	}
	tokens, err := s.o.Store.ListAPITokens(ctx)
	if err != nil {
		return settingsPageData{}, err
	}
	items := api.TokenListItems(tokens)
	acts, err := s.latestTokenActions(r, items)
	if err != nil {
		return settingsPageData{}, err
	}
	var audit []store.SecretAudit
	if s.o.Secrets != nil {
		if audit, err = s.o.Secrets.Audit(ctx, 10); err != nil {
			return settingsPageData{}, err
		}
	}
	mode := s.auth.Mode() // once: the page shows one mode even while it switches
	return settingsPageData{
		Form:   formFrom(eff),
		DryRun: eff.DryRun(), Overridden: len(stored) > 0,
		Mode: eff.EffectiveMode(), Pending: pending,
		Base:    baseURLView{URL: base, Source: baseSrc, Suggest: suggest, Return: systemPath},
		Backup:  backupFormFrom(eff),
		Backups: backupsFrom(eff), Password: passwordView{Shown: mode == config.AuthPassword},
		Tokens: items, TokenActions: acts, Server: s.serverState(eff),
		Login: loginFormFrom(eff, mode), LoginOn: passwordView{Shown: mode == config.AuthNone},
		Agent: agentForm{MCP: eff.API.MCP}, Audit: audit,
	}, nil
}

// withFlash returns r with err as its "err" query value, for pages rendered as the answer to a post.
func withFlash(r *http.Request, key, msg string) *http.Request {
	r2 := r.Clone(r.Context())
	u := *r.URL
	q := u.Query()
	q.Set(key, msg)
	u.RawQuery = q.Encode()
	r2.URL = &u
	return r2
}

// formSettings saves the intervals form. Nothing is saved unless everything is valid.
func (s *Server) formSettings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	d, err := s.settingsData(r)
	if err != nil {
		return err
	}
	f := settingsForm{
		AniListSync: r.PostFormValue("anilist_sync"), FeedPoll: r.PostFormValue("feed_interval"),
		Backfill: r.PostFormValue("backfill"), Track: r.PostFormValue("track"),
	}
	var lines []string
	if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, f.fields()); err != nil {
		lines = strings.Split(err.Error(), "\n")
	}
	if len(lines) > 0 {
		errs := formErrs{}
		errs.splitErrors(lines, settingsFieldKeys)
		d.Form = f
		d.Errs = errs.finish()
		s.render(w, r, http.StatusOK, "system", "System", "system", d)
		return nil
	}
	redirect(w, r, systemPath, "Settings saved. They apply to the next run and the next scheduled job.", "")
	return nil
}

// formSettingsReset puts the intervals back to their defaults (the mode, the grace period,
// the stall timeout and the connection settings stay: they change only by their own forms).
func (s *Server) formSettingsReset(w http.ResponseWriter, r *http.Request) error {
	if err := settings.Reset(r.Context(), s.o.Store, advancedKeys...); err != nil {
		return err
	}
	redirect(w, r, systemPath, "Back to the defaults.", "")
	return nil
}

// --- mode ---

// modeBack is the page a mode switch returns to: What to download, else Settings.
func modeBack(r *http.Request) string {
	if r.FormValue("back") == "/settings/downloads" {
		return "/settings/downloads"
	}
	return "/settings"
}

// formMode switches the mode at once: a mode change is easy to undo, so it asks nothing.
func (s *Server) formMode(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	target := r.PostFormValue("mode")
	if !slices.Contains(config.Modes, target) {
		return badRequest("mode must be one of %s", strings.Join(config.Modes, ", "))
	}
	if err := s.setMode(ctx, target); err != nil {
		return err
	}
	s.log.Info("mode changed through the web UI", "mode", target)
	client := "the download client (" + s.clientName(ctx) + ")"
	msg := map[string]string{
		config.ModeDryRun:  "Dry run is on: runs plan and record decisions, nothing is sent to " + client + ".",
		config.ModeApprove: "Approve mode: runs queue their picks; nothing is added to " + client + " until you approve it.",
		config.ModeAuto:    "Dry run is off: the next run adds releases to " + client + ".",
	}[target]
	redirect(w, r, modeBack(r), msg, "")
	return nil
}

// setMode stores the mode.
func (s *Server) setMode(ctx context.Context, mode string) error {
	_, err := settings.SetMany(ctx, s.o.Store, s.o.Config, map[string]string{"mode": mode})
	return err
}

// --- qBittorrent connection test ---

func (s *Server) qbitTest(ctx context.Context) *doctor.Report {
	if s.o.QBitTest != nil {
		return s.o.QBitTest(ctx)
	}
	return doctor.Run(ctx, doctor.Options{Config: s.o.Config, Store: s.o.Store, Secrets: s.o.Secrets, HTTP: s.o.HTTP,
		Only: []string{doctor.CheckQBittorrent}})
}

// --- optional features: quality upgrades and organise ---

// upgradesForm is the quality upgrades card as text, so that a rejected submission shows
// what was typed. Errs are the errors of a refused save by field name.
type upgradesForm struct {
	Enabled, SkipWatched          bool
	CutoffResolution, CutoffGroup string
	Errs                          formErrs
}

func upgradesFormFrom(c *config.Config) upgradesForm {
	return upgradesForm{
		Enabled: c.Upgrades.Enabled, SkipWatched: c.Upgrades.SkipWatched,
		CutoffResolution: c.FormatSettingHuman("upgrades.cutoff_resolution"),
		CutoffGroup:      c.FormatSettingHuman("upgrades.cutoff_group_rank"),
	}
}

// organiseForm is the organise card as text; Errs as in upgradesForm.
type organiseForm struct {
	Mode, Template    string
	MoveRemoveTorrent bool
	// Layout is organise.layout = "jellyfin".
	Layout bool
	Errs   formErrs
}

func organiseFormFrom(c *config.Config) organiseForm {
	mode := c.Organise.Mode
	// The stored text may differ in case or spacing; show the mode it means.
	if m, err := organise.ParseMode(mode); err == nil {
		mode = string(m)
	}
	return organiseForm{Mode: mode, Template: c.Organise.Template, MoveRemoveTorrent: c.Organise.MoveRemoveTorrent,
		Layout: c.Organise.Layout == config.LayoutJellyfin}
}

// organiseModes are the choices of the organise mode.
var organiseModes = []string{"off", "hardlink", "copy", "move"}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// saveCard stores the settings of one card of a settings page. Each value is checked on its
// own and the values that parse are checked together (as settings.Store checks them), so that
// every wrong field is marked in one answer; then all are stored. A refusal comes back as the
// card's errors by field name: fields maps a setting key to its input, msgs says in the owner's
// words what is wrong with an input (the setting's own message names the key and may quote the
// value).
func (s *Server) saveCard(ctx context.Context, texts, fields, msgs map[string]string) formErrs {
	lines := s.cardProblems(ctx, texts)
	if len(lines) == 0 {
		if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, texts); err != nil {
			lines = strings.Split(err.Error(), "\n")
		}
	}
	return cardErrs(lines, fields, msgs)
}

// cardProblems checks the values of a card as saveCard does, without storing them: one
// message per problem, none when every value is valid.
func (s *Server) cardProblems(ctx context.Context, texts map[string]string) []string {
	var lines []string
	cur := s.effective(ctx)
	next := *cur
	for k, t := range texts {
		raw, err := config.ParseSetting(k, settings.Normalize(k, t))
		if err == nil {
			err = next.SetSettingJSON(k, raw)
		}
		if err != nil {
			lines = append(lines, err.Error())
		}
	}
	before, err := settings.SaveProblems(ctx, s.o.Store, cur)
	if err != nil {
		return append(lines, err.Error())
	}
	now, err := settings.SaveProblems(ctx, s.o.Store, &next)
	if err != nil {
		return append(lines, err.Error())
	}
	for _, p := range now {
		if !slices.Contains(before, p) {
			lines = append(lines, p)
		}
	}
	return lines
}

// cardErrs turns the problems of a card into its errors by field name as saveCard describes;
// nil when there are none.
func cardErrs(lines []string, fields, msgs map[string]string) formErrs {
	if len(lines) == 0 {
		return nil
	}
	errs := formErrs{}
	errs.splitErrors(lines, fields)
	for f, m := range msgs {
		if errs[f] != "" {
			errs[f] = m
		}
	}
	return errs.finish()
}

// formUpgrades saves the quality upgrades card. A refused save shows the page again with what
// was typed and the errors at their fields.
func (s *Server) formUpgrades(w http.ResponseWriter, r *http.Request) error {
	f := upgradesForm{
		Enabled: r.PostFormValue("enabled") != "", SkipWatched: r.PostFormValue("skip_watched") != "",
		CutoffResolution: r.PostFormValue("cutoff_resolution"), CutoffGroup: r.PostFormValue("cutoff_group_rank"),
	}
	f.Errs = s.saveCard(r.Context(), map[string]string{
		"upgrades.enabled": boolText(f.Enabled), "upgrades.skip_watched": boolText(f.SkipWatched),
		"upgrades.cutoff_resolution": f.CutoffResolution, "upgrades.cutoff_group_rank": f.CutoffGroup,
	}, map[string]string{"upgrades.cutoff_resolution": "cutoff_resolution", "upgrades.cutoff_group_rank": "cutoff_group_rank"},
		map[string]string{"cutoff_resolution": "A resolution looks like 1080p.", "cutoff_group_rank": "Use a whole number, 0 or more."})
	if f.Errs != nil {
		return s.qualityPageWith(w, r, nil, &f)
	}
	redirectAt(w, r, "/settings/quality#upgrades", "Quality upgrade settings saved.", "")
	return nil
}

// formOrganise saves the organise card; a refusal is shown as in formUpgrades.
func (s *Server) formOrganise(w http.ResponseWriter, r *http.Request) error {
	f := organiseForm{
		Mode: r.PostFormValue("mode"), Template: r.PostFormValue("template"),
		MoveRemoveTorrent: r.PostFormValue("move_remove_torrent") != "",
		Layout:            r.PostFormValue("layout") != "",
	}
	layout := ""
	if f.Layout {
		layout = config.LayoutJellyfin
	}
	f.Errs = s.saveCard(r.Context(), map[string]string{
		"organise.mode": f.Mode, "organise.template": f.Template,
		"organise.move_remove_torrent": boolText(f.MoveRemoveTorrent), "organise.layout": layout,
	}, map[string]string{"organise.mode": "mode", "organise.template": "template"},
		map[string]string{"mode": "Choose off, hardlink, copy or move."})
	// The template's own message says what is wrong; two of them quote the template.
	if m, _, quoted := strings.Cut(f.Errs["template"], " in template "); quoted {
		f.Errs["template"] = m + " in the template."
	}
	if f.Errs != nil {
		d, err := s.libraryData(r, nil)
		if err != nil {
			return err
		}
		d.Organise = f
		s.renderLibrary(w, r, http.StatusOK, d)
		return nil
	}
	redirectAt(w, r, libraryPath+"#organise", "Organise settings saved.", "")
	return nil
}

// backupForm is the backup card as text; Errs as in upgradesForm. The backup settings are
// read when the service starts, so a change applies after a restart.
type backupForm struct {
	Enabled, IncludeSecrets bool
	Interval, Keep, Dir     string
	Errs                    formErrs
}

func backupFormFrom(c *config.Config) backupForm {
	return backupForm{Enabled: c.Backup.Enabled, IncludeSecrets: c.Backup.IncludeSecrets,
		Interval: c.FormatSettingHuman("backup.interval"), Keep: c.FormatSetting("backup.keep"), Dir: c.Backup.Dir}
}

// formBackup saves the backup card; a refusal is shown as in formUpgrades.
func (s *Server) formBackup(w http.ResponseWriter, r *http.Request) error {
	f := backupForm{
		Enabled: r.PostFormValue("enabled") != "", IncludeSecrets: r.PostFormValue("include_secrets") != "",
		Interval: strings.TrimSpace(r.PostFormValue("interval")), Keep: strings.TrimSpace(r.PostFormValue("keep")),
		Dir: strings.TrimSpace(r.PostFormValue("dir")),
	}
	f.Errs = s.saveCard(r.Context(), map[string]string{
		"backup.enabled": boolText(f.Enabled), "backup.include_secrets": boolText(f.IncludeSecrets),
		"backup.interval": f.Interval, "backup.keep": f.Keep, "backup.dir": f.Dir,
	}, map[string]string{"backup.interval": "interval", "backup.keep": "keep", "backup.dir": "dir"},
		map[string]string{"interval": "Use a duration of at least 1m, for example 24h or 1d.", "keep": "Use a whole number, 1 or more.",
			"dir": "Use an absolute path such as /srv/backups."})
	if f.Errs != nil {
		d, err := s.settingsData(r)
		if err != nil {
			return err
		}
		d.Backup = f
		s.render(w, r, http.StatusOK, "system", "System", "system", d)
		return nil
	}
	redirectAt(w, r, systemPath+"#backup", "Backup settings saved. They apply after a restart.", "")
	return nil
}
