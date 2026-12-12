// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/gates"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// What to download (docs/adr/0004-ui-tiers.md §4): one question with presets, and the cap.
// A preset is a setting of three gates (gates.ApplyDownloadPreset); the page says in plain
// words what each would do for this library. The chain editor is "Custom", under Diagnostics.

// presetText is the heading and the plain-words detail of a preset for cfg's values.
func presetText(name string, cfg gates.Config) (title, detail string) {
	switch name {
	case gates.DownloadAllMissing:
		return "Everything missing", "Every episode you do not have yet, back to episode 1. The daily limit below keeps a big backlog from arriving at once."
	case gates.DownloadNewOnly:
		return "Only new episodes", fmt.Sprintf("Episodes that aired in the last %d days. Nothing older is fetched, so there is no backfill.", cfg.AirDate.Days)
	case gates.DownloadKeepPace:
		return "Keep pace with what I watch", fmt.Sprintf("Episodes after the one you last watched on your list, at most %d ahead per series.", cfg.LookAhead.Max)
	}
	return "Custom", "A download chain you set up yourself."
}

// presetView is one choice of the question.
type presetView struct {
	Key, Title, Detail string
	Checked            bool
	// Preview says in plain words what the preset would do for this library; empty when it
	// could not be worked out.
	Preview string
}

// presetsView is the question: the presets, and Custom when the gates fit none.
type presetsView struct {
	Presets []presetView
	// Custom is the choice shown, and kept unless the user picks another one, when the gates
	// in force fit no preset.
	Custom   presetView
	IsCustom bool
	// OtherGates is set when gates the presets do not touch differ from a fresh install.
	OtherGates bool
	// PerDay is the limit on downloads per 24 hours; 0 is no limit.
	PerDay int
	// PerDayRaw is what was typed there when a save was refused; it wins over PerDay.
	PerDayRaw string
	// Errs are the errors of a refused save by field name ("preset", "per_day").
	Errs formErrs
}

// libraryCount is what a gate setting would look for in this library.
type libraryCount struct {
	Episodes, Series, Known int
}

// hypotheticalGates answers the calculator's read of the global gate overrides with a patch
// of our own, so that it works out what a setting would do without saving it.
type hypotheticalGates struct {
	wanted.Reader
	patch gates.Patch
}

func (h hypotheticalGates) GetSettingJSON(ctx context.Context, key string, v any) error {
	if key != wanted.SettingGates {
		return h.Reader.GetSettingJSON(ctx, key, v)
	}
	if h.patch == nil {
		return store.ErrNotFound
	}
	return json.Unmarshal(h.patch.JSON(), v)
}

// HeldSeries passes the ID conflicts through (wanted.HeldReader).
func (h hypotheticalGates) HeldSeries(ctx context.Context) (map[int64][]string, error) {
	if hr, ok := h.Reader.(wanted.HeldReader); ok {
		return hr.HeldSeries(ctx)
	}
	return nil, nil
}

// countFor counts the episodes the library would look for with cfg as the global gates; the
// series' own choices still apply. It is the wanted calculation, so it does not search.
func (s *Server) countFor(ctx context.Context, cfg gates.Config) (libraryCount, error) {
	file := s.effective(ctx).Gates
	c := wanted.New(hypotheticalGates{Reader: s.o.Store, patch: gates.Diff(file, cfg)}, nil)
	c.SetGates(file)
	all, err := c.All(ctx)
	if err != nil {
		return libraryCount{}, err
	}
	out := libraryCount{Known: len(all)}
	for _, r := range all {
		if n := len(r.Wanted); n > 0 {
			out.Episodes += n
			out.Series++
		}
	}
	return out, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// previewText puts a count in plain words, with how long the daily limit would spread it.
func previewText(c libraryCount, perDay int) string {
	switch {
	case c.Known == 0:
		return "Nothing to count yet: no series have been imported."
	case c.Episodes == 0:
		return "Would look for nothing: every episode this covers is already here."
	}
	t := fmt.Sprintf("Would look for %s in %s.", plural(c.Episodes, "episode", "episodes"), plural(c.Series, "series", "series"))
	if perDay > 0 && c.Episodes > perDay {
		t += fmt.Sprintf(" At %d a day that takes about %s.", perDay, plural((c.Episodes+perDay-1)/perDay, "day", "days"))
	}
	return t
}

// buildPresets works out the question for the global gates cfg.
func (s *Server) buildPresets(ctx context.Context, cfg gates.Config) presetsView {
	cur := gates.DownloadPresetOf(cfg)
	v := presetsView{IsCustom: cur == gates.DownloadCustom, OtherGates: gates.OtherGatesCustomised(cfg)}
	if cfg.RunCaps.Enabled {
		v.PerDay = cfg.RunCaps.PerDay
	}
	preview := func(c gates.Config) string {
		n, err := s.countFor(ctx, c)
		if err != nil {
			s.log.Warn("counting what a download preset would do", "err", err)
			return ""
		}
		return previewText(n, v.PerDay)
	}
	for _, name := range gates.DownloadPresets {
		next, err := gates.ApplyDownloadPreset(cfg, name)
		if err != nil {
			continue
		}
		title, detail := presetText(name, next)
		v.Presets = append(v.Presets, presetView{Key: name, Title: title, Detail: detail, Checked: cur == name, Preview: preview(next)})
	}
	if v.IsCustom {
		v.Custom = presetView{Key: gates.DownloadCustom, Title: "Custom", Checked: true, Preview: preview(cfg),
			Detail: "Your own download chain: " + customSummary(cfg) + "."}
	}
	return v
}

// customSummary says in a few words what the three gates of a custom setting do.
func customSummary(c gates.Config) string {
	var parts []string
	if c.ListProgress.Enabled {
		if c.ListProgress.Offset > 0 {
			parts = append(parts, fmt.Sprintf("after your list progress, keeping the last %d watched", c.ListProgress.Offset))
		} else {
			parts = append(parts, "after your list progress")
		}
	}
	if c.AirDate.Enabled {
		parts = append(parts, fmt.Sprintf("only what aired in the last %d days", c.AirDate.Days))
	}
	if c.LookAhead.Enabled {
		parts = append(parts, fmt.Sprintf("at most %d unwatched ahead", c.LookAhead.Max))
	}
	if len(parts) == 0 {
		parts = append(parts, "every missing episode")
	}
	return strings.Join(parts, ", ")
}

type downloadsPageData struct {
	Presets presetsView
	// Mode is the run mode in force.
	Mode    string
	Pending int
	// Timing is the "Waiting and stalled downloads" form, with "How long a pick waits".
	Timing timingForm
}

// Switch is the page's mode choice: every mode, the one in force checked.
func (d downloadsPageData) Switch() modeSwitch {
	v := newModeSwitch(d.Mode, d.Mode, "", config.Modes...)
	v.LabelledBy = "dry-run"
	return v
}

// modeSwitch is the mode choice (template "modeswitch"), shared by What to download and setup
// step 5. Errs holds a refused mode under "mode".
type modeSwitch struct {
	Options []modeOption
	Errs    formErrs
	// LabelledBy is the id of a heading that names the group; the legend is left out then.
	LabelledBy string
}

type modeOption struct {
	Value, Label, Tone, Detail    string
	Checked, Current, Recommended bool
}

// newModeSwitch offers the modes in offer, with checked selected, current (the mode in force,
// "" to not mark it) and recommended ("" for none) marked.
func newModeSwitch(checked, current, recommended string, offer ...string) modeSwitch {
	words := map[string]modeOption{
		config.ModeDryRun:  {Label: "dry run", Tone: "warn", Detail: "Runs plan and record decisions, but nothing is sent to the download client."},
		config.ModeApprove: {Label: "approve", Tone: "info", Detail: "Runs queue their picks in the approval queue; nothing is added until you approve it."},
		config.ModeAuto:    {Label: "auto", Tone: "ok", Detail: "Runs add the releases they pick to the download client."},
	}
	var v modeSwitch
	for _, m := range offer {
		o := words[m]
		o.Value, o.Checked, o.Current, o.Recommended = m, m == checked, m == current, m == recommended
		v.Options = append(v.Options, o)
	}
	return v
}

// timingForm is the grace period, the stall timeout and approval.expire as text, so that a
// refused save shows what was typed; Errs are the errors of a refused save by field name.
type timingForm struct {
	Grace, StallTimeout, Expire string
	Errs                        formErrs
}

func (s *Server) downloadsData(ctx context.Context) (downloadsPageData, error) {
	cfg, _, err := s.globalGates(ctx)
	if err != nil {
		return downloadsPageData{}, err
	}
	pending, err := s.o.Store.CountPendingApprovals(ctx)
	if err != nil {
		return downloadsPageData{}, err
	}
	grace, err := wanted.Grace(ctx, s.o.Store)
	if err != nil {
		return downloadsPageData{}, err
	}
	eff := s.effective(ctx)
	return downloadsPageData{Presets: s.buildPresets(ctx, cfg), Mode: eff.EffectiveMode(), Pending: pending,
		Timing: timingForm{Grace: config.Duration(grace).Human(), StallTimeout: eff.FormatSettingHuman("dispatch.stall_timeout"),
			Expire: eff.FormatSettingHuman("approval.expire")},
	}, nil
}

func (s *Server) downloadsPage(w http.ResponseWriter, r *http.Request) error {
	d, err := s.downloadsData(r.Context())
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "downloads", "What to download", "downloads", d)
	return nil
}

// checkPreset reports whether preset can be applied: empty and custom keep the gates as they are.
func checkPreset(preset string) error {
	if preset != "" && preset != gates.DownloadCustom && !gates.ValidDownloadPreset(preset) {
		return fmt.Errorf("%q is not one of %s", preset, strings.Join(gates.DownloadPresets, ", "))
	}
	return nil
}

// parsePerDay reads the daily limit; blank keeps it (set is false).
func parsePerDay(perDay string) (n int, set bool, err error) {
	if perDay = strings.TrimSpace(perDay); perDay == "" {
		return 0, false, nil
	}
	n, err = strconv.Atoi(perDay)
	if err != nil || n < 0 {
		return 0, false, fmt.Errorf("%q is not a whole number of 0 or more (0 = no limit)", perDay)
	}
	return n, true, nil
}

// applyDownloads stores the preset (empty or custom: keep the gates as they are) and the
// per-day limit (blank: keep it) as the global gates. Nothing is stored unless it is valid.
func (s *Server) applyDownloads(ctx context.Context, preset, perDay string) error {
	cfg, _, err := s.globalGates(ctx)
	if err != nil {
		return err
	}
	if err := checkPreset(preset); err != nil {
		return badRequest("preset: %v", err)
	}
	if preset != "" && preset != gates.DownloadCustom {
		if cfg, err = gates.ApplyDownloadPreset(cfg, preset); err != nil {
			return badRequest("%v", err)
		}
	}
	n, set, err := parsePerDay(perDay)
	if err != nil {
		return badRequest("downloads per day: %v", err)
	}
	if set {
		cfg.RunCaps.PerDay = n
		cfg.RunCaps.Enabled = n > 0 || cfg.RunCaps.PerRun > 0
	}
	return s.saveGlobalGates(ctx, gates.Diff(s.effective(ctx).Gates, cfg))
}

// saveDownloads stores the form's preset and daily limit; what is refused comes back by field
// ("preset", "per_day", "" for the rest), nil when it was stored.
func (s *Server) saveDownloads(ctx context.Context, preset, perDay string) (formErrs, error) {
	errs := formErrs{}
	if err := checkPreset(preset); err != nil {
		errs.add("preset", err.Error())
	}
	if _, _, err := parsePerDay(perDay); err != nil {
		errs.add("per_day", err.Error())
	}
	if len(errs) == 0 {
		err := s.applyDownloads(ctx, preset, perDay)
		var he *route.HTTPError
		switch {
		case errors.As(err, &he):
			errs.add("", he.Msg)
		case err != nil:
			return nil, err
		}
	}
	return errs.finish(), nil
}

// keep shows what was chosen and typed, not what is stored, with the errors of the refusal.
func (pv *presetsView) keep(preset, perDay string, errs formErrs) {
	for i := range pv.Presets {
		pv.Presets[i].Checked = pv.Presets[i].Key == preset
	}
	pv.Custom.Checked = preset == gates.DownloadCustom
	pv.PerDayRaw, pv.Errs = perDay, errs
}

func (s *Server) formDownloads(w http.ResponseWriter, r *http.Request) error {
	preset, perDay := r.PostFormValue("preset"), strings.TrimSpace(r.PostFormValue("per_day"))
	errs, err := s.saveDownloads(r.Context(), preset, perDay)
	if err != nil {
		return err
	}
	if errs != nil {
		d, err := s.downloadsData(r.Context())
		if err != nil {
			return err
		}
		d.Presets.keep(preset, perDay, errs)
		s.render(w, r, http.StatusOK, "downloads", "What to download", "downloads", d)
		return nil
	}
	redirect(w, r, "/settings/downloads", "Saved. It applies to the next run.", "")
	return nil
}

// formDownloadsExpire saves how long a pick waits for a decision in approve mode. A refused
// save shows the page again with what was typed and the field marked.
func (s *Server) formDownloadsExpire(w http.ResponseWriter, r *http.Request) error {
	expire := strings.TrimSpace(r.PostFormValue("expire"))
	errs := s.saveCard(r.Context(), map[string]string{"approval.expire": expire},
		map[string]string{"approval.expire": "expire"}, expireHints)
	if errs != nil {
		d, err := s.downloadsData(r.Context())
		if err != nil {
			return err
		}
		d.Timing.Expire, d.Timing.Errs = expire, errs
		s.render(w, r, http.StatusOK, "downloads", "What to download", "downloads", d)
		return nil
	}
	redirectAt(w, r, "/settings/downloads#timing", "How long a pick waits is saved.", "")
	return nil
}

var expireHints = map[string]string{"expire": "Use a duration longer than zero, for example 7d."}

// formDownloadsTiming saves the grace period, the stall timeout and how long a pick waits
// together: nothing is stored unless all are valid.
func (s *Server) formDownloadsTiming(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	f := timingForm{Grace: strings.TrimSpace(r.PostFormValue("wanted_grace")), StallTimeout: strings.TrimSpace(r.PostFormValue("stall_timeout")), Expire: strings.TrimSpace(r.PostFormValue("expire"))}
	stall := map[string]string{"dispatch.stall_timeout": f.StallTimeout, "approval.expire": f.Expire}
	grace, lines := parseGrace(f.Grace)
	lines = append(lines, s.cardProblems(ctx, stall)...)
	if len(lines) == 0 {
		if _, err := settings.SetMany(ctx, s.o.Store, s.o.Config, stall); err != nil {
			lines = strings.Split(err.Error(), "\n")
		}
	}
	if len(lines) == 0 {
		if err := s.o.Store.SetSettingJSON(ctx, wanted.SettingGrace, grace.String()); err != nil {
			return err
		}
		redirectAt(w, r, "/settings/downloads#timing", "Saved. It applies to the next run.", "")
		return nil
	}
	f.Errs = cardErrs(lines, map[string]string{"wanted_grace": "wanted_grace", "dispatch.stall_timeout": "stall_timeout", "approval.expire": "expire"},
		map[string]string{"stall_timeout": "Use a duration longer than zero, for example 2h or 1d.", "expire": expireHints["expire"]})
	d, err := s.downloadsData(ctx)
	if err != nil {
		return err
	}
	d.Timing = f
	s.render(w, r, http.StatusOK, "downloads", "What to download", "downloads", d)
	return nil
}

// parseGrace reads the grace period: a duration of zero or more.
func parseGrace(text string) (time.Duration, []string) {
	grace, err := config.ParseHumanDuration(text)
	if err != nil {
		return 0, []string{fmt.Sprintf("wanted_grace: %q is not a duration such as \"7d\", \"48h\" or \"15m\"", text)}
	}
	if grace < 0 {
		return 0, []string{"wanted_grace: must not be negative"}
	}
	return grace, nil
}

// --- a series' own choice ---

// seriesDownloadView is the "Download for this series" control, the data of the
// "seriesdownload" partial.
type seriesDownloadView struct {
	Choice string
	// Global is the title of the global setting, for "like all my series".
	Global string
}

func (s *Server) seriesDownload(ctx context.Context, own gates.Patch) (seriesDownloadView, error) {
	cfg, _, err := s.globalGates(ctx)
	if err != nil {
		return seriesDownloadView{}, err
	}
	title, _ := presetText(gates.DownloadPresetOf(cfg), cfg)
	return seriesDownloadView{Choice: gates.SeriesChoiceOf(own), Global: title}, nil
}

// setSeriesChoice saves the simple "Download for this series" choice: it replaces the choice
// and leaves the series' other overrides. The form, PATCH /api/series/{id} and the
// set_series_download tool share it.
func (s *Server) setSeriesChoice(ctx context.Context, id int64, choice string) error {
	return api.DomainErr(s.settingsWriter().SetSeriesChoice(ctx, id, choice))
}

// formSeriesDownload saves the simple choice of POST /series/{id}/gates: it replaces the
// choice and leaves the series' other overrides (the per-gate fields of its engine details).
func (s *Server) formSeriesDownload(w http.ResponseWriter, r *http.Request, id int64) error {
	back := seriesBackOf(r, id, "overview", "download")
	choice := r.PostFormValue("choice")
	if err := s.setSeriesChoice(r.Context(), id, choice); err != nil {
		return err
	}
	msg := "This series follows the global setting."
	if choice != gates.SeriesFollow {
		msg = "Saved. It applies to the next run."
	}
	redirect(w, r, back, msg, "")
	return nil
}
