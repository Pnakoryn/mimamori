// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/covers"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Cross-provider ID mapping: a series' external IDs, the conflicts the mapping
// reports, and what the user decides about them (merge two series, keep them apart,
// detach an ID).

func (s *Server) detach(ctx context.Context, id int64, ns, ext string) error {
	cur, err := s.o.Store.GetExternalID(ctx, ns, ext)
	if errors.Is(err, store.ErrNotFound) || err == nil && cur.SeriesID != id {
		return &route.HTTPError{Status: http.StatusNotFound, Msg: fmt.Sprintf("series %d has no %s:%s", id, ns, ext)}
	}
	if err != nil {
		return err
	}
	err = s.o.Store.WithTx(ctx, func(tx *store.Tx) error {
		if err := tx.DeleteExternalID(ctx, ns, ext); err != nil {
			return err
		}
		return tx.RejectExternalID(ctx, ns, ext, id)
	})
	if err != nil {
		return err
	}
	s.log.Info("external ID detached", "series", id, "id", ns+":"+ext)
	return s.reload(ctx)
}

// conflictViews returns the conflicts with the given status ("" = all), newest first,
// with the titles of their series.
func (s *Server) conflictViews(ctx context.Context, status store.ConflictStatus) ([]api.ConflictView, error) {
	cs, err := s.o.Store.ListIDConflicts(ctx, status)
	if err != nil {
		return nil, err
	}
	title := func(id int64) string {
		if id == 0 {
			return ""
		}
		sr, err := s.o.Store.GetSeries(ctx, id)
		if err != nil {
			return ""
		}
		return api.DisplayTitle(api.NewSeriesView(sr, "", nil))
	}
	out := make([]api.ConflictView, 0, len(cs))
	for i := len(cs) - 1; i >= 0; i-- {
		c := cs[i]
		v := api.ConflictView{ID: c.ID, Kind: string(c.Kind), Namespace: c.Namespace, ExternalID: c.ExternalID,
			SeriesID: c.SeriesID, SeriesTitle: title(c.SeriesID), OtherSeriesID: c.OtherSeriesID,
			OtherTitle: title(c.OtherSeriesID), OtherID: c.OtherID, Source: c.Source, Hold: c.Hold, Detail: c.Detail,
			Status: string(c.Status), Resolution: c.Resolution, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
		v.Mergeable = c.Status == store.ConflictOpen && v.SeriesTitle != "" && v.OtherTitle != "" &&
			c.OtherSeriesID != c.SeriesID
		out = append(out, v)
	}
	return out, nil
}

// merge merges series from into into (store.MergeSeries) and reloads the engine.
func (s *Server) merge(ctx context.Context, into, from int64) error {
	if from == 0 || into == from {
		return badRequest("there is no second series to merge")
	}
	if _, err := s.o.Store.GetSeries(ctx, into); err != nil {
		return err
	}
	gone, err := s.o.Store.GetSeries(ctx, from)
	if err != nil {
		return err
	}
	if err := s.o.Store.WithTx(ctx, func(tx *store.Tx) error { return tx.MergeSeries(ctx, into, from) }); err != nil {
		return err
	}
	if s.o.Config.DataDir != "" {
		covers.Remove(s.coversDir(), gone.CoverFile) // into keeps its own cover
	}
	s.log.Info("series merged", "into", into, "from", from)
	return s.reload(ctx)
}

// back is where a form about the mapping returns to: the page it was sent from (a series
// page or the dashboard), else the dashboard.
func back(r *http.Request) string {
	return postedBack(r, "/")
}

func (s *Server) formDetachID(w http.ResponseWriter, r *http.Request) error {
	id, err := s.seriesID(r)
	if err != nil {
		return err
	}
	ns, ext := r.PostFormValue("namespace"), r.PostFormValue("external_id")
	if err := s.detach(r.Context(), id, ns, ext); err != nil {
		return err
	}
	redirect(w, r, seriesBack(id, "details", "ids"),
		fmt.Sprintf("%s:%s is no longer this series; the next sync gives its entry a series of its own.", ns, ext), "")
	return nil
}

func (s *Server) formMergeConflict(w http.ResponseWriter, r *http.Request) error {
	c, err := api.OpenConflict(r, s.o.Store)
	if err != nil {
		return err
	}
	into, err := strconv.ParseInt(r.PostFormValue("into"), 10, 64)
	if err != nil || into != c.SeriesID && into != c.OtherSeriesID {
		return badRequest("into must be %d or %d", c.SeriesID, c.OtherSeriesID)
	}
	from := c.SeriesID
	if into == from {
		from = c.OtherSeriesID
	}
	if err := s.merge(r.Context(), into, from); err != nil {
		return err
	}
	if err := s.o.Store.SetIDConflictStatus(r.Context(), c.ID, store.ConflictResolved,
		fmt.Sprintf("merged series %d into %d", from, into)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	redirect(w, r, seriesBackOf(r, into, "overview", ""), fmt.Sprintf("Merged series %d into this one.", from), "")
	return nil
}

func (s *Server) formDismissConflict(w http.ResponseWriter, r *http.Request) error {
	c, err := api.OpenConflict(r, s.o.Store)
	if err != nil {
		return err
	}
	if err := s.o.Store.SetIDConflictStatus(r.Context(), c.ID, store.ConflictDismissed, "kept apart"); err != nil {
		return err
	}
	redirect(w, r, back(r), "The series are kept apart.", "")
	return nil
}
