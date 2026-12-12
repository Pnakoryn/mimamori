// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Settings > Quality (docs/adr/0004-ui-tiers.md §4): a preset instead of the rules and
// ranking editors, the preferred groups as one list, one language choice. The preset is not
// a mode the engine knows: it is a small change to the stored rules and ranking
// (rules.ApplyPreset), and whatever is stored decides what the page shows (rules.DetectPreset),
// so a setup edited in the diagnostics editors shows as Custom.

type qualityChoice struct {
	Value             string
	Title, Summary    string
	Current, Disabled bool
}

type qualityPageData struct {
	Presets []qualityChoice
	// Custom is true when the stored setup is no preset; Current is the preset in force.
	Custom  bool
	Current rules.Preset
	// Languages are the choices; CurrentLanguage is the one in force (custom when none).
	Languages       []qualityChoice
	CurrentLanguage rules.Language
	// Media is the per-kind form of the Custom language choice.
	Media mediaForm
	// Upgrades is the quality upgrades form.
	Upgrades upgradesForm
}

// qualityReader is what the page needs from the store; *store.Store and *store.Tx satisfy it.
type qualityReader interface {
	settings.SettingReader
	ListRules(ctx context.Context) ([]store.Rule, error)
}

// qualityState reads the stored rules and ranking and the preset they make.
func (s *Server) qualityState(ctx context.Context, st qualityReader) (rs []store.Rule, rk rules.Ranking, cur rules.Preset, err error) {
	if rs, err = st.ListRules(ctx); err != nil {
		return nil, rk, "", err
	}
	if rk, err = s.loadRanking(ctx, st); err != nil {
		return nil, rk, "", err
	}
	var chosen rules.Preset
	if err = st.GetSettingJSON(ctx, rules.SettingPreset, &chosen); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, rk, "", err
	}
	return rs, rk, rules.DetectPreset(chosen, rs, rk, s.o.Config.Preferences), nil
}

func (s *Server) qualityPage(w http.ResponseWriter, r *http.Request) error {
	return s.qualityPageWith(w, r, nil, nil)
}

// qualityPageWith renders the page; media, when given, is a refused Custom language form,
// upgrades a refused quality upgrades form.
func (s *Server) qualityPageWith(w http.ResponseWriter, r *http.Request, media *mediaForm, upgrades *upgradesForm) error {
	ctx := r.Context()
	_, rk, cur, err := s.qualityState(ctx, s.o.Store)
	if err != nil {
		return err
	}
	d := qualityPageData{Current: cur, Custom: cur == rules.PresetCustom, CurrentLanguage: rules.DetectLanguage(rk.Media)}
	if upgrades != nil {
		d.Upgrades = *upgrades
	} else {
		d.Upgrades = upgradesFormFrom(s.effective(ctx))
	}
	for _, p := range rules.Presets() {
		d.Presets = append(d.Presets, qualityChoice{string(p), p.Title(), p.Summary(), p == cur, false})
	}
	if d.Custom {
		d.Presets = append(d.Presets, qualityChoice{string(rules.PresetCustom), rules.PresetCustom.Title(),
			rules.PresetCustom.Summary(), true, true})
	}
	for _, l := range rules.Languages() {
		d.Languages = append(d.Languages, qualityChoice{Value: string(l), Title: l.Title(), Summary: l.Summary(), Current: l == d.CurrentLanguage})
	}
	if media != nil {
		d.Media, d.CurrentLanguage = *media, rules.LangCustom
		for i := range d.Languages {
			d.Languages[i].Current = false
		}
	} else {
		var g rules.MediaPrefs
		if rk.Media != nil {
			g = rk.Media.Global
		}
		d.Media = newMediaForm(g)
	}
	s.render(w, r, http.StatusOK, "quality", "Quality settings", "quality", d)
	return nil
}

// formQualityPreset switches to a preset. Leaving a custom setup replaces its rules and ranking
// and needs the confirmation box; between presets only the resolutions and the size limit
// change.
func (s *Server) formQualityPreset(w http.ResponseWriter, r *http.Request) error {
	p := rules.Preset(r.PostFormValue("preset"))
	needsConfirm, err := s.applyQualityPreset(r.Context(), p, r.PostFormValue("confirm") == "1")
	var refused *cutoffRefused
	if errors.As(err, &refused) {
		redirect(w, r, "/settings/quality", "", refused.Error())
		return nil
	}
	if err != nil {
		return err
	}
	if needsConfirm {
		redirect(w, r, "/settings/quality", "", "Your setup is custom. Tick the box to replace its rules and ranking with "+p.Title()+".")
		return nil
	}
	s.log.Info("quality preset changed through the web UI", "preset", p)
	redirect(w, r, "/settings/quality", p.Title()+" is on. It applies from the next run.", "")
	return nil
}

// cutoffRefused is a preset the upgrade cutoff does not allow; nothing was stored.
type cutoffRefused struct{ error }

func (e *cutoffRefused) Unwrap() error { return e.error }

// applyQualityPreset switches to p. It changes nothing and answers needsConfirm when the
// setup is custom and confirm is false. The web form, PUT /api/presets/quality and the MCP
// tool call it.
func (s *Server) applyQualityPreset(ctx context.Context, p rules.Preset, confirm bool) (needsConfirm bool, err error) {
	if !p.Valid() {
		return false, badRequest("%q is not a quality preset", p)
	}
	prefs := s.o.Config.Preferences
	err = s.o.Store.WithTx(ctx, func(tx *store.Tx) error {
		rs, rk, cur, err := s.qualityState(ctx, tx)
		if err != nil {
			return err
		}
		if cur == rules.PresetCustom && !confirm {
			needsConfirm = true
			return nil
		}
		out, nrk, rebuilt := rules.ApplyPreset(p, cur, rs, rk, prefs)
		if rebuilt {
			for _, old := range rs {
				if err := tx.DeleteRule(ctx, old.ID); err != nil {
					return err
				}
			}
		}
		for _, rl := range out {
			if rl.ID != 0 {
				err = tx.UpdateRule(ctx, rl)
			} else {
				_, err = tx.CreateRule(ctx, rl)
			}
			if err != nil {
				return err
			}
		}
		if prob := settings.RankingCutoffProblem(s.effective(ctx), nrk); prob != "" {
			return &cutoffRefused{badRequest("%s is not applied: %s", p.Title(), prob)}
		}
		if err := tx.SetSettingJSON(ctx, rules.SettingRanking, nrk); err != nil {
			return err
		}
		return tx.SetSettingJSON(ctx, rules.SettingPreset, p)
	})
	return needsConfirm, err
}

// formQualityLanguage sets the one language choice: a preset sets the sub, dual and dub
// policies of the global preferences, nothing else; Custom stores every field of its form.
func (s *Server) formQualityLanguage(w http.ResponseWriter, r *http.Request) error {
	l := rules.Language(r.PostFormValue("language"))
	if l == rules.LangCustom {
		p, refused := readMediaForm(r)
		if refused != nil {
			return s.qualityPageWith(w, r, refused, nil)
		}
		if err := s.setMedia(r.Context(), 0, p); err != nil {
			return err
		}
		redirectAt(w, r, "/settings/quality#language", "Your languages and formats are saved. They apply from the next run.", "")
		return nil
	}
	if err := s.applyLanguage(r.Context(), l, ""); err != nil {
		return err
	}
	redirectAt(w, r, "/settings/quality#language", l.Title()+" is preferred. It applies from the next run.", "")
	return nil
}

// applyLanguage stores the language choice and, when hardsub is not empty, the policy for
// releases with burned-in subtitles.
func (s *Server) applyLanguage(ctx context.Context, l rules.Language, hardsub rules.Policy) error {
	if l != rules.LangSubs && l != rules.LangDual && l != rules.LangDub {
		return badRequest("%q is not a language choice", l)
	}
	return s.o.Store.WithTx(ctx, func(tx *store.Tx) error {
		rk, err := s.loadRanking(ctx, tx)
		if err != nil {
			return err
		}
		rk = rules.ApplyLanguage(rk, l)
		if hardsub != "" {
			rk.Media.Global.Hardsub = hardsub
			if err := rk.Validate(); err != nil {
				return badRequest("%v", err)
			}
		}
		return tx.SetSettingJSON(ctx, rules.SettingRanking, rk)
	})
}
