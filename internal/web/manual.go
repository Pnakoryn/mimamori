// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Manual search and grab (docs/DESIGN.md §4.2.11): the API under /api/series/{id}/search and
// /api/series/{id}/grab and the search page of a series. The work is done by manual.Service.

// grabMessage describes what a grab did, for the flash message.
func grabMessage(o *manual.Outcome) string {
	eps := library.FormatRanges(o.Hit.Episodes)
	title := o.Hit.Release.Title
	switch o.Entry.Action {
	case dispatch.ActionWouldAdd:
		return fmt.Sprintf("Dry run: would add “%s” (episodes %s) to %s; nothing was sent to the download client.",
			title, eps, o.Entry.SavePath)
	case dispatch.ActionQueued:
		return fmt.Sprintf("Queued “%s” (episodes %s) for approval as #%d.", title, eps, o.Entry.ApprovalID)
	case dispatch.ActionAdopted:
		return fmt.Sprintf("“%s” (episodes %s) was in the download client already; it is tracked now.", title, eps)
	case dispatch.ActionSkipped:
		return fmt.Sprintf("“%s” is already downloading; nothing was added again.", title)
	default:
		// Added: the message below.
	}
	msg := fmt.Sprintf("Added “%s” (episodes %s) to the download client.", title, eps)
	if len(o.Requested) > 0 {
		msg += fmt.Sprintf(" Episodes %s were held back and are wanted again (download again).", library.FormatRanges(o.Requested))
	}
	return msg
}

// --- UI ---

type searchPageData struct {
	SeriesID    int64
	SeriesTitle string
	Mode        string
	// Searched is set when a search is stored for the series; Result is that search.
	Searched bool
	Result   api.SearchBody
	// Failure is the alert for the sources that failed, nil when none did.
	Failure *sourceFailure
}

func (s *Server) searchPage(w http.ResponseWriter, r *http.Request) error {
	if s.o.Manual == nil {
		return api.ErrNoManual
	}
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	ser, err := s.o.Store.GetSeries(r.Context(), id)
	if err != nil {
		return err
	}
	d := searchPageData{SeriesID: id, SeriesTitle: store.DisplayTitle(id, ser.TitleRomaji, ser.TitleEnglish, ser.TitleNative),
		Mode: s.effective(r.Context()).EffectiveMode()}
	res, err := s.o.Manual.Last(r.Context(), id)
	switch {
	case errors.Is(err, manual.ErrNoSearch):
	case err != nil:
		return api.ManualErr(err)
	default:
		d.Searched, d.Result = true, api.NewSearchBody(res, s.effective(r.Context()).EffectiveMode())
		d.Failure = searchFailure(res.Queries, res.Errors)
	}
	s.render(w, r, http.StatusOK, "search", "Search releases", "series", d)
	return nil
}

// flashBack redirects to the search page with the message, or with the problem when err is
// one the user can act on; other errors are returned.
func flashBack(w http.ResponseWriter, r *http.Request, back, msg string, err error) error {
	if err == nil {
		redirect(w, r, back, msg, "")
		return nil
	}
	var he *route.HTTPError
	if me := api.ManualErr(err); errors.As(me, &he) {
		redirect(w, r, back, "", he.Msg)
		return nil
	}
	return err
}

func (s *Server) formSearch(w http.ResponseWriter, r *http.Request) error {
	if s.o.Manual == nil {
		return api.ErrNoManual
	}
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d/search", id)
	res, err := s.o.Manual.Search(r.Context(), id, r.PostFormValue("query"))
	if err != nil {
		return flashBack(w, r, back, "", err)
	}
	if len(res.Errors) > 0 { // the page shows the failure under Results
		redirect(w, r, back+"#results", "", "")
		return nil
	}
	redirect(w, r, back, fmt.Sprintf("%d releases found.", len(res.Hits)), "")
	return nil
}

func (s *Server) formGrab(w http.ResponseWriter, r *http.Request) error {
	if s.o.Manual == nil {
		return api.ErrNoManual
	}
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d/search", id)
	out, err := s.o.Manual.Grab(r.Context(), id, r.PostFormValue("infohash"), r.PostFormValue("confirm") == "yes")
	if err != nil {
		// Whatever went wrong (a client that cannot be reached, a release that must be pinned
		// first) is for the user to read on the page.
		msg := err.Error()
		var he *route.HTTPError
		if me := api.ManualErr(err); errors.As(me, &he) {
			msg = he.Msg
		} else {
			msg = "Cannot add the release: " + msg
		}
		redirect(w, r, back, "", msg)
		return nil
	}
	redirect(w, r, back, grabMessage(out), "")
	return nil
}

// formRetry is the series page's "Try again" of a download the built-in client refused:
// started afresh once the file in its way is gone, refused again (and said so) while it is there.
func (s *Server) formRetry(w http.ResponseWriter, r *http.Request) error {
	if s.o.Manual == nil {
		return api.ErrNoManual
	}
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d", id)
	out, err := s.o.Manual.Retry(r.Context(), id)
	var tw *client.InTheWayError
	switch {
	case errors.As(err, &tw):
		redirect(w, r, back, "", "Refused again: "+tw.Path+" is still there and is not the download's own, so nothing was written over it. Move or delete that file, then try again.")
	case err != nil:
		msg := "Cannot try again: " + err.Error()
		var he *route.HTTPError
		if me := api.ManualErr(err); errors.As(me, &he) {
			msg = he.Msg
		}
		redirect(w, r, back, "", msg)
	case out.Entry.Action == dispatch.ActionWouldAdd:
		redirect(w, r, back, "Dry run: would start the download again; nothing was sent to the download client.", "")
	default:
		redirect(w, r, back, "The download started again.", "")
	}
	return nil
}

func (s *Server) formSearchPin(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d/search", id)
	if err := s.addPinFor(r, id, string(store.PinInfoHash), r.PostFormValue("infohash")); err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, back, "", he.Msg)
			return nil
		}
		return err
	}
	redirect(w, r, back, "Release pinned to this series.", "")
	return nil
}
