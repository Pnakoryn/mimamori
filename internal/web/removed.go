// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/library"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// removedOf lists the episodes of a series the user removed, by episode. Archived ones
// (ledger.ReasonArchived) are not in it: the series folder was moved on purpose.
func (s *Server) removedOf(ctx context.Context, seriesID int64) ([]api.RemovedView, error) {
	recs, err := ledger.Load(ctx, s.o.Store, seriesID)
	if err != nil {
		return nil, err
	}
	out := []api.RemovedView{}
	for ep, r := range recs[seriesID] {
		if r.State == ledger.AcquiredRemoved && r.Reason != ledger.ReasonArchived {
			out = append(out, api.RemovedView{Episode: ep, Path: r.LocalPath, Reason: r.Reason, Since: r.UpdatedAt})
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Episode < out[k].Episode })
	return out, nil
}

// problemsOf are the messages of the library problems of a series.
func (s *Server) problemsOf(ctx context.Context, seriesID int64) ([]string, error) {
	ps, err := library.LoadProblems(ctx, s.o.Store)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range ps {
		if p.SeriesID == seriesID {
			out = append(out, p.Message)
		}
	}
	return out, nil
}

func (s *Server) formRedownload(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	back := fmt.Sprintf("/series/%d#episodes", id)
	err = s.requestAgain(r.Context(), id, formEpisodes(r), false)
	var he *route.HTTPError
	if errors.As(err, &he) {
		redirect(w, r, back, "", he.Msg)
		return nil
	}
	if err != nil {
		return err
	}
	redirect(w, r, back, "The episode will be downloaded again on the next run.", "")
	return nil
}

// formEpisodes reads the "episode" fields of a form: numbers, or comma-separated lists. A
// value that is not a number becomes 0, which requestAgain rejects.
func formEpisodes(r *http.Request) []int {
	_ = r.ParseForm()
	var eps []int
	for _, v := range r.PostForm["episode"] {
		for _, part := range strings.Split(v, ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(part))
			eps = append(eps, n)
		}
	}
	return eps
}

func (s *Server) formConfirmRemoval(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	if err := library.ConfirmRemoval(r.Context(), s.o.Store, id); err != nil {
		return err
	}
	redirect(w, r, fmt.Sprintf("/series/%d", id), "Confirmed: the next library scan marks the missing episodes removed.", "")
	return nil
}
