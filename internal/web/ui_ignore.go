// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// actionPast is the action in the words of a flash message.
func actionPast(a string) string {
	switch a {
	case api.ActSkip:
		return "skipped"
	case api.ActBlock:
		return "blocked"
	}
	return "requested again"
}

// ignoreForm is a submitted ignore control. Whole-series actions (scope "all") and every
// bulk action ask for confirmation first.
type ignoreForm struct {
	Action  string
	Episode string // "3-5, 8"
	All     bool
	Reason  string
	Confirm bool
	Series  []int64
	Formats []string
	// Specials selects the series of the formats SPECIAL, OVA and MOVIE.
	Specials bool
	// Replace replaces episodes on disk with another release (download again only).
	Replace bool
	Back    string
}

func readIgnoreForm(r *http.Request) (ignoreForm, error) {
	if err := r.ParseForm(); err != nil {
		return ignoreForm{}, badRequest("reading the form: %v", err)
	}
	f := ignoreForm{Action: r.PostFormValue("action"), Episode: strings.TrimSpace(r.PostFormValue("episodes")),
		All: r.PostFormValue("scope") == "all", Reason: strings.TrimSpace(r.PostFormValue("reason")),
		Confirm: r.PostFormValue("confirm") == "yes", Formats: r.PostForm["format"], Specials: r.PostFormValue("specials") != "",
		Replace: r.PostFormValue("replace") == "yes"}
	if !api.ValidAction(f.Action) {
		return f, badRequest("choose skip, block or download again")
	}
	for _, v := range r.PostForm["series"] {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return f, badRequest("%q is not a series id", v)
		}
		f.Series = append(f.Series, id)
	}
	return f, nil
}

func (f ignoreForm) selector() api.Selector {
	return api.Selector{Range: f.Episode, All: f.All, Reason: f.Reason, Confirm: f.Confirm, Replace: f.Replace}
}

func (f ignoreForm) bulk() api.BulkBody {
	return api.BulkBody{SeriesIDs: f.Series, Formats: f.Formats, Specials: f.Specials, Reason: f.Reason, Confirm: f.Confirm}
}

// confirmIgnoreData is the page that asks before a whole-series action.
type confirmIgnoreData struct {
	Form    ignoreForm
	Action  string
	Effects []api.IgnoreEffect
	Total   int
	Post    string // where the confirmation goes
	Cancel  string
	// Verb is the submit button ("Skip 6 episodes"), Question the h1 and page title.
	Verb, Question string
}

func (s *Server) renderConfirm(w http.ResponseWriter, r *http.Request, f ignoreForm, effs []api.IgnoreEffect, post string) {
	d := confirmIgnoreData{Form: f, Action: f.Action, Effects: effs, Post: post, Cancel: f.Back}
	for i := range effs {
		effs[i].Count, effs[i].Ranges = len(effs[i].Episodes), library.FormatRanges(effs[i].Episodes)
		d.Total += effs[i].Count
	}
	eps := plural(d.Total, "episode", "episodes")
	if f.Action == api.ActRedownload {
		d.Verb = "Download " + eps + " again"
		d.Question = d.Verb + "?"
	} else {
		d.Verb = strings.ToUpper(f.Action[:1]) + f.Action[1:] + " " + eps
		d.Question = d.Verb + " of " + plural(len(effs), "series", "series") + "?"
	}
	s.render(w, r, http.StatusOK, "confirm_ignore", d.Question, "series", d)
}

// formIgnoreSeries is POST /series/{id}/ignore: skip, block or download again, for some
// episodes at once or (after a confirmation) for the whole series.
func (s *Server) formIgnoreSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := seriesBack(id, "settings", "ignore")
	f, err := readIgnoreForm(r)
	if err == nil {
		f.Back = back
		if f.All && !f.Confirm {
			sr, gerr := s.o.Store.GetSeries(r.Context(), id)
			if gerr != nil {
				return gerr
			}
			eff, rerr := s.resolveIgnore(r.Context(), f.Action, sr, f.selector())
			if rerr == nil {
				s.renderConfirm(w, r, f, []api.IgnoreEffect{eff}, fmt.Sprintf("/series/%d/ignore", id))
				return nil
			}
			err = rerr
		} else {
			if offer, oerr := s.replaceOffer(r.Context(), f, id); oerr != nil || offer != nil {
				if oerr != nil {
					return oerr
				}
				return s.renderSeries(w, r, id, nil, &seriesRefusal{Ignore: &ignoreView{Episodes: f.Episode, Reason: f.Reason, Replace: offer}})
			}
			var eff api.IgnoreEffect
			if eff, err = s.ignoreOne(r.Context(), f.Action, id, f.selector()); err == nil {
				redirect(w, r, back, ignoreFlash(f.Action, eff), "")
				return nil
			}
		}
	}
	var he *route.HTTPError
	if errors.As(err, &he) {
		return s.renderSeries(w, r, id, nil, &seriesRefusal{Ignore: &ignoreView{Episodes: f.Episode, Reason: f.Reason, All: f.All, Errs: ignoreErrs(he),
			Nothing: strings.Contains(he.Msg, nothingRefusal)}})
	}
	return err
}

// ignoreFlash says what an ignore action on one series did.
func ignoreFlash(action string, eff api.IgnoreEffect) string {
	var msg []string
	switch {
	case len(eff.Replaced) == 1:
		msg = append(msg, fmt.Sprintf("Episode %d will be replaced: the next check looks for another release, and the file on disk is deleted once the new one is there.", eff.Replaced[0]))
	case len(eff.Replaced) > 1:
		msg = append(msg, fmt.Sprintf("Episodes %s will be replaced: the next check looks for other releases, and the files on disk are deleted once the new ones are there.", library.FormatRanges(eff.Replaced)))
	}
	switch {
	case action == api.ActRedownload && eff.Count > 0:
		msg = append(msg, "The episodes will be downloaded again on the next run.")
	case action == api.ActRedownload && len(eff.Replaced) > 0:
		// The replacement says it all.
	case eff.Count == 1:
		msg = append(msg, fmt.Sprintf("1 episode %s.", actionPast(action)))
	default:
		msg = append(msg, fmt.Sprintf("%d episodes %s.", eff.Count, actionPast(action)))
	}
	return strings.Join(slices.Concat(msg, eff.Notes, eff.Problems), " ")
}

// replaceOffer is the offer to replace episodes on disk with another release: "download
// again" of named episodes, some of them on disk, without the replacement asked for. Nil
// when there is nothing to offer.
func (s *Server) replaceOffer(ctx context.Context, f ignoreForm, id int64) (*replaceView, error) {
	if f.Action != api.ActRedownload || f.All || f.Replace {
		return nil, nil
	}
	eps, _ := f.selector().Explicit() // a bad selection is ignoreOne's to refuse
	if len(eps) == 0 {
		return nil, nil
	}
	disk, err := s.onDisk(ctx, id, eps)
	if err != nil || len(disk) == 0 {
		return nil, err
	}
	v := &replaceView{Sentence: onDiskSentence(diskEpisodes(disk)), Episodes: library.FormatRanges(diskEpisodes(disk)),
		Count: len(disk), Others: library.FormatRanges(slices.DeleteFunc(eps, func(e int) bool { return slices.Contains(diskEpisodes(disk), e) }))}
	for _, d := range disk {
		v.Files = append(v.Files, d.File.Path)
	}
	return v, nil
}

// listBack is where a bulk action returns to: the series list as the user filtered it (the
// form's back field, a /series URL), else the unfiltered list.
func listBack(r *http.Request) string {
	b := postedBack(r, "/series")
	if b == "/series" || strings.HasPrefix(b, "/series?") {
		return b
	}
	return "/series"
}

// formIgnoreBulk is POST /ignore: whole series chosen on the series list, or the specials.
func (s *Server) formIgnoreBulk(w http.ResponseWriter, r *http.Request) error {
	f, err := readIgnoreForm(r)
	if err != nil {
		redirect(w, r, listBack(r), "", err.Error())
		return nil
	}
	f.Back = listBack(r)
	effs, sel, err := s.bulkResolve(r.Context(), f.Action, f.bulk())
	var he *route.HTTPError
	if errors.As(err, &he) {
		msg := he.Msg
		if strings.HasPrefix(msg, "give series_ids") {
			msg = "Tick at least one series."
		}
		return s.renderListRefused(w, r, f.Back, bulkForm{Series: f.Series, Reason: f.Reason, Errs: formErrs{"": msg}})
	}
	if err != nil {
		return err
	}
	if len(effs) == 0 {
		redirect(w, r, f.Back, "Nothing to change.", "")
		return nil
	}
	if !f.Confirm {
		s.renderConfirm(w, r, f, effs, "/ignore")
		return nil
	}
	total := 0
	for i := range effs {
		if err := s.applyIgnore(r.Context(), f.Action, &effs[i], sel); err != nil {
			if errors.As(err, &he) {
				redirect(w, r, f.Back, "", he.Msg)
				return nil
			}
			return err
		}
		total += effs[i].Count
	}
	redirect(w, r, f.Back, fmt.Sprintf("%d episodes of %d series %s.", total, len(effs), actionPast(f.Action)), "")
	return nil
}
