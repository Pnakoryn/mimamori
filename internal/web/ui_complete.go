// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/watchsync"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// finishedRow is a "finished watching" prompt: a candidate with the score input that
// fits the account's format.
type finishedRow struct {
	watchdone.Candidate
	// Label, Max and Step are the score input's visible label and attributes; Max is ""
	// for a format this code does not know (the server then refuses any score).
	Label, Max, Step string
	// Score is the typed value of a refused form; Errs its errors by field name.
	Score string
	Errs  formErrs
	// CSRF and From (the page the form is on: "series" or "") are the form's hidden fields.
	CSRF, From string
}

// completeForm is a refused "Mark completed" form to show again.
type completeForm struct {
	ID    int64
	Score string
	Errs  formErrs
}

// scoreInput says how the input of AniList score format format looks.
func scoreInput(format string) (label, maxAttr, step string) {
	switch format {
	case "POINT_100":
		maxAttr = "100"
	case "POINT_10_DECIMAL":
		maxAttr, step = "10", "0.1"
	case "POINT_10":
		maxAttr = "10"
	case "POINT_5":
		maxAttr = "5"
	case "POINT_3":
		maxAttr = "3"
	default:
		return "Score", "", "1"
	}
	if step == "" {
		step = "1"
	}
	return "Score (0–" + maxAttr + ")", maxAttr, step
}

func (s *Server) watchDone(r *http.Request) watchdone.Deps {
	d := watchdone.Deps{Store: s.o.Store, Lists: s.o.Syncer, DryRun: s.dryRun(r.Context()), Via: "ui", Now: s.now}
	if p := route.PrincipalOf(r); p != nil {
		d.Actor = p.User
	}
	return d
}

// finishedRows lists the prompts, with the refused form f (may be nil) filled in. A failing
// AniList read hides the prompts rather than the page.
func (s *Server) finishedRows(r *http.Request, from string, f *completeForm) []finishedRow {
	cands, err := watchdone.Finished(r.Context(), s.watchDone(r))
	if err != nil {
		s.log.Warn("finished watching", "err", err)
		return nil
	}
	csrf := ""
	if p := route.PrincipalOf(r); p != nil {
		csrf = p.CSRF
	}
	rows := make([]finishedRow, 0, len(cands))
	for _, c := range cands {
		row := finishedRow{Candidate: c, CSRF: csrf, From: from}
		row.Label, row.Max, row.Step = scoreInput(c.ScoreFormat)
		if f != nil && f.ID == c.SeriesID {
			row.Score, row.Errs = f.Score, f.Errs
		}
		rows = append(rows, row)
	}
	return rows
}

// syncLine is what the series page says about the progress sync: the Jellyfin user and when
// the played items were last read; nil when the sync has not run or has no user.
type syncLine struct {
	User string
	At   time.Time
}

func (s *Server) syncLine(r *http.Request) *syncLine {
	ctx := r.Context()
	var raw string
	if err := s.o.Store.GetSettingJSON(ctx, watchsync.LastCheckedSetting, &raw); err != nil {
		return nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil
	}
	for _, inst := range s.instances(ctx) {
		if u, _ := inst.Settings["user"].(string); inst.Kind == provider.KindMediaServer && strings.TrimSpace(u) != "" {
			return &syncLine{User: strings.TrimSpace(u), At: at}
		}
	}
	return nil
}

// completeBack is the page a complete form came from.
func completeBack(r *http.Request, id int64) string {
	if r.PostFormValue("from") == "series" {
		return seriesBack(id, "", "")
	}
	return "/"
}

// renderBack shows the page of a refused form again (200, docs/UI.md "Form errors").
func (s *Server) renderBack(w http.ResponseWriter, r *http.Request, id int64, f *completeForm) error {
	if r.PostFormValue("from") == "series" {
		return s.renderSeries(w, r, id, f, nil)
	}
	return s.renderDashboard(w, r, f)
}

// formComplete marks a series completed on AniList with the typed score (empty: none).
func (s *Server) formComplete(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	raw := strings.TrimSpace(r.PostFormValue("score"))
	var score float64
	if raw != "" {
		if score, err = strconv.ParseFloat(raw, 64); err != nil {
			return s.renderBack(w, r, id, &completeForm{ID: id, Score: raw, Errs: formErrs{"score": "Enter a number."}})
		}
	}
	err = watchdone.Complete(r.Context(), s.watchDone(r), id, score)
	var inv *watchdone.InvalidError
	var conf *watchdone.ConflictError
	switch {
	case errors.As(err, &inv):
		return s.renderBack(w, r, id, &completeForm{ID: id, Score: raw, Errs: formErrs{"score": inv.Msg}})
	case errors.As(err, &conf):
		redirect(w, r, completeBack(r, id), "", conf.Msg)
		return nil
	case err != nil:
		return err
	}
	title := fmt.Sprintf("Series %d", id)
	if sr, gerr := s.o.Store.GetSeries(r.Context(), id); gerr == nil {
		title = sr.Title()
	}
	redirect(w, r, completeBack(r, id), title+" marked completed on AniList.", "")
	return nil
}

// formCompleteDismiss hides the prompt until the progress changes.
func (s *Server) formCompleteDismiss(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	err = watchdone.Dismiss(r.Context(), s.watchDone(r), id)
	var conf *watchdone.ConflictError
	if errors.As(err, &conf) {
		redirect(w, r, completeBack(r, id), "", conf.Msg)
		return nil
	} else if err != nil {
		return err
	}
	redirect(w, r, completeBack(r, id), "Hidden until you watch more.", "")
	return nil
}
