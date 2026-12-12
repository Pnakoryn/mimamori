// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// wholeSeriesMode reports whether nothing of the series is on disk or on its way: then the
// fetch button downloads the whole series.
//
// A series that needs attention is never in whole mode: the grid hides what is on its way
// behind the attention reason, so the facts are not known.
func wholeSeriesMode(grid []api.EpisodeView, attention []string) bool {
	if len(attention) > 0 {
		return false
	}
	for _, e := range grid {
		switch e.Why {
		case "local", "in_flight", "archived", string(whyReplacing):
			return false
		}
	}
	return true
}

// fetchableEpisodes are the episodes the fetch button requests. Whole mode: every expected
// episode, the user's skips, blocks and removals included. Missing mode: those held back
// by a gate or the ledger state unavailable; skipped, blocked and removed episodes and the
// facts (present, in flight, not aired...) stay out.
func fetchableEpisodes(grid []api.EpisodeView, whole bool) []int {
	var out []int
	for _, e := range grid {
		if e.Why == api.WhyNotAired || e.Why == api.WhyCountUnknown {
			continue
		}
		if whole {
			out = append(out, e.Episode)
			continue
		}
		switch e.Why {
		case "list_status", "format", "list_progress", "air_date", "look_ahead", "unavailable":
			out = append(out, e.Episode)
		}
	}
	return out
}

// fetchView is what the series page shows of the fetch button.
type fetchView struct {
	Whole  bool
	Ranges string
}

// fetchButton is the button's data, nil when there is nothing to fetch.
func fetchButton(grid []api.EpisodeView, attention []string) *fetchView {
	whole := wholeSeriesMode(grid, attention)
	eps := fetchableEpisodes(grid, whole)
	if len(eps) == 0 {
		return nil
	}
	return &fetchView{Whole: whole, Ranges: library.FormatRanges(eps)}
}

func (s *Server) formFetchMissing(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d#episodes", id)
	d, err := s.seriesDetail(r, id)
	if err != nil {
		return err
	}
	if d.Gates.DownloadsNothing() { // checked before monitoring is turned on
		redirect(w, r, back, "", nothingMsg(api.DisplayTitle(d.SeriesView)))
		return nil
	}
	whole := wholeSeriesMode(d.Grid, d.Attention)
	eps := fetchableEpisodes(d.Grid, whole) // never from the form
	if len(eps) == 0 {
		redirect(w, r, back, "", "Nothing to download: no episode is held back.")
		return nil
	}
	if len(eps) > api.MaxRedownload {
		redirect(w, r, back, "", fmt.Sprintf("Too many episodes (%d, at most %d).", len(eps), api.MaxRedownload))
		return nil
	}
	ranges := library.FormatRanges(eps)
	mode := "the missing episodes"
	if whole {
		mode = "the whole series"
	}
	if r.PostFormValue("confirm") != "1" {
		msg := fmt.Sprintf("This downloads %s (episodes %s).", mode, ranges)
		if !d.Monitored {
			msg += " This starts monitoring the series."
		}
		redirect(w, r, back, msg+" Confirm to continue.", "")
		return nil
	}
	if !d.Monitored {
		if err := s.o.Store.SetSeriesMonitored(r.Context(), id, true); err != nil {
			return err
		}
	}
	if err := s.requestAgain(r.Context(), id, eps, true); err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			redirect(w, r, back, "", he.Msg)
			return nil
		}
		return err
	}
	dry, err := s.startSeriesSearch(r.Context(), id)
	var he *route.HTTPError
	var msg string
	switch {
	case errors.As(err, &he) && he.Status == http.StatusConflict && strings.HasPrefix(he.Msg, "not set up"):
		msg = fmt.Sprintf("Episodes %s requested; nothing is searched until setup is finished.", ranges)
	case errors.As(err, &he) && he.Status == http.StatusConflict, errors.Is(err, api.ErrNoRunner):
		msg = fmt.Sprintf("Episodes %s requested; the search starts with the next run.", ranges)
	case err != nil:
		return err
	case dry:
		msg = fmt.Sprintf("Episodes %s requested; searching now. Dry run is on: nothing is downloaded.", ranges)
	default:
		msg = fmt.Sprintf("Episodes %s requested; searching now.", ranges)
	}
	redirect(w, r, back, msg, "")
	return nil
}
