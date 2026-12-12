// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
)

// listPanel is the "Your list" panel of the series Overview: the stored entry on the
// AniList follow target, or the refused form with the typed values.
type listPanel struct {
	Status, Progress, Score string
	// MaxProgress is the episode count, "" when unknown.
	MaxProgress string
	// ShowScore is false when the account's score format could not be read; Label, Max and
	// Step are then empty.
	ShowScore        bool
	Label, Max, Step string
	DryRun           bool
	Errs             formErrs
}

// listForm is a refused "Your list" form to show again.
type listForm struct {
	Status, Progress, Score string
	Errs                    formErrs
}

// listPanelOf builds the panel of series id; nil when the series has no entry on the follow
// target. f (may be nil) is the refused form.
func (s *Server) listPanelOf(r *http.Request, id int64, episodes *int, f *listForm) (*listPanel, error) {
	e, ok, format, err := watchdone.EntryFor(r.Context(), s.watchDone(r), id)
	if err != nil || !ok {
		return nil, err
	}
	p := &listPanel{Status: e.Status, Progress: strconv.Itoa(e.Progress), DryRun: s.dryRun(r.Context())}
	if episodes != nil && *episodes > 0 {
		p.MaxProgress = strconv.Itoa(*episodes)
	}
	if format != "" {
		p.ShowScore = true
		p.Label, p.Max, p.Step = scoreInput(format)
	}
	if f != nil {
		p.Status, p.Progress, p.Score, p.Errs = f.Status, f.Progress, f.Score, f.Errs
	}
	return p, nil
}

// formListEntry saves the status, progress and score typed on the "Your list" panel.
func (s *Server) formListEntry(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	f := &listForm{Status: r.PostFormValue("status"), Progress: strings.TrimSpace(r.PostFormValue("progress")),
		Score: strings.TrimSpace(r.PostFormValue("score")), Errs: formErrs{}}
	e := watchdone.Edit{Status: animelist.Status(f.Status)}
	if f.Progress != "" {
		n, perr := strconv.Atoi(f.Progress)
		if perr != nil {
			f.Errs.add("progress", "Enter a whole number.")
		}
		e.Progress = &n
	}
	if f.Score != "" {
		v, perr := strconv.ParseFloat(f.Score, 64)
		if perr != nil {
			f.Errs.add("score", "Enter a number.")
		}
		e.Score = &v
	}
	d := s.watchDone(r)
	if r.PostFormValue("action") == "plus1" {
		cur, ok, _, gerr := watchdone.EntryFor(r.Context(), d, id)
		if gerr != nil {
			return gerr
		}
		if ok {
			n := cur.Progress + 1
			e.Progress = &n
			e.Status = animelist.Status(cur.Status)
			if e.Status == animelist.StatusPlanning {
				e.Status = animelist.StatusCurrent
			}
			f.Status, f.Progress = string(e.Status), strconv.Itoa(n)
		}
	}
	if len(f.Errs) == 0 {
		err = watchdone.Save(r.Context(), d, id, e)
		var inv *watchdone.InvalidError
		var conf *watchdone.ConflictError
		switch {
		case err == nil:
			redirect(w, r, seriesBack(id, "", "your-list"), "", "")
			return nil
		case errors.As(err, &inv):
			field := "score"
			switch {
			case strings.HasPrefix(inv.Msg, "progress"):
				field = "progress"
			case strings.HasPrefix(inv.Msg, "unknown list status"):
				field = "status"
			}
			f.Errs.add(field, inv.Msg)
		case errors.As(err, &conf):
			f.Errs.add("", conf.Msg)
		default:
			return err
		}
	}
	f.Errs = f.Errs.finish()
	return s.renderSeries(w, r, id, nil, &seriesRefusal{List: f})
}
