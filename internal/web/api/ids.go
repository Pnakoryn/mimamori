// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Cross-provider ID mapping: a series' external IDs, the conflicts the mapping
// reports, and what the user decides about them (merge two series, keep them apart,
// detach an ID).

// ExternalIDView is an ID of a series at another site.
type ExternalIDView struct {
	Namespace string    `json:"namespace"`
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	Entry     bool      `json:"entry"`
	URL       string    `json:"url,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// siteURLs are the pages of an entry at the sites the mapping knows.
var siteURLs = map[string]string{
	"anilist": "https://anilist.co/anime/%s",
	"mal":     "https://myanimelist.net/anime/%s",
	"kitsu":   "https://kitsu.app/anime/%s",
	"anidb":   "https://anidb.net/anime/%s",
}

// entryURL returns the page of an entry at its site, "" for an unknown site.
func entryURL(namespace, id string) string {
	if f, ok := siteURLs[namespace]; ok {
		return fmt.Sprintf(f, id)
	}
	return ""
}

// ExternalIDViews describes ids with the pages of their entries.
func ExternalIDViews(ids []store.ExternalID) []ExternalIDView {
	out := make([]ExternalIDView, 0, len(ids))
	for _, e := range ids {
		out = append(out, ExternalIDView{Namespace: e.Namespace, ID: e.ID, Source: e.Source, Entry: e.Entry,
			URL: entryURL(e.Namespace, e.ID), UpdatedAt: e.UpdatedAt})
	}
	return out
}

// ListExternalIDs is GET /api/series/{id}/ids.
func (a *API) ListExternalIDs(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	ids, err := a.Store.ExternalIDsOf(r.Context(), id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, ExternalIDViews(ids))
	return nil
}

// DetachExternalID removes an external ID from a series and remembers that it does not
// belong there: the next sync puts the entry with that ID on a series of its own (a split).
func (a *API) DetachExternalID(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	if err := a.Backend.Detach(r.Context(), id, r.PathValue("namespace"), r.PathValue("external_id")); err != nil {
		return err
	}
	return a.ListExternalIDs(w, r)
}

// ConflictView is a conflict of the ID mapping.
type ConflictView struct {
	ID            int64     `json:"id"`
	Kind          string    `json:"kind"`
	Namespace     string    `json:"namespace"`
	ExternalID    string    `json:"external_id"`
	SeriesID      int64     `json:"series_id"`
	SeriesTitle   string    `json:"series_title"`
	OtherSeriesID int64     `json:"other_series_id"`
	OtherTitle    string    `json:"other_title"`
	OtherID       string    `json:"other_id"`
	Source        string    `json:"source"`
	Hold          bool      `json:"hold"`
	Detail        string    `json:"detail"`
	Status        string    `json:"status"`
	Resolution    string    `json:"resolution"`
	Mergeable     bool      `json:"mergeable"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ListConflicts is GET /api/conflicts.
func (a *API) ListConflicts(w http.ResponseWriter, r *http.Request) error {
	status := store.ConflictStatus(r.URL.Query().Get("status"))
	switch status {
	case "":
		status = store.ConflictOpen
	case "all":
		status = ""
	case store.ConflictOpen, store.ConflictResolved, store.ConflictDismissed:
	default:
		return badRequest("status must be open, resolved, dismissed or all")
	}
	out, err := a.Backend.Conflicts(r.Context(), status)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// OpenConflict returns the open conflict named by the path.
func OpenConflict(r *http.Request, st *store.Store) (store.IDConflict, error) {
	id, err := PathID(r)
	if err != nil {
		return store.IDConflict{}, err
	}
	c, err := st.GetIDConflict(r.Context(), id)
	if err != nil {
		return c, err
	}
	if c.Status != store.ConflictOpen {
		return c, conflict("conflict %d is %s", id, c.Status)
	}
	return c, nil
}

// MergeConflict merges the two series of a conflict: they are one show. The body may name
// the series to keep ({"into": id}, one of the two); the conflict's series_id by default.
func (a *API) MergeConflict(w http.ResponseWriter, r *http.Request) error {
	c, err := OpenConflict(r, a.Store)
	if err != nil {
		return err
	}
	var b struct {
		Into int64 `json:"into"`
	}
	if r.ContentLength != 0 {
		if err := Decode(r, &b); err != nil {
			return err
		}
	}
	into, from := c.SeriesID, c.OtherSeriesID
	if b.Into == from {
		into, from = from, into
	} else if b.Into != 0 && b.Into != into {
		return badRequest("into must be %d or %d", c.SeriesID, c.OtherSeriesID)
	}
	if err := a.Backend.Merge(r.Context(), into, from); err != nil {
		return err
	}
	if err := a.Store.SetIDConflictStatus(r.Context(), c.ID, store.ConflictResolved,
		fmt.Sprintf("merged series %d into %d", from, into)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return a.writeConflict(w, r, c.ID)
}

// DismissConflict keeps the two series of a conflict apart: the claim is ignored from now
// on and holds nothing.
func (a *API) DismissConflict(w http.ResponseWriter, r *http.Request) error {
	c, err := OpenConflict(r, a.Store)
	if err != nil {
		return err
	}
	if err := a.Store.SetIDConflictStatus(r.Context(), c.ID, store.ConflictDismissed, "kept apart"); err != nil {
		return err
	}
	return a.writeConflict(w, r, c.ID)
}

func (a *API) writeConflict(w http.ResponseWriter, r *http.Request, id int64) error {
	all, err := a.Backend.Conflicts(r.Context(), "")
	if err != nil {
		return err
	}
	for _, v := range all {
		if v.ID == id {
			route.WriteJSON(w, http.StatusOK, v)
			return nil
		}
	}
	route.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "status": store.ConflictResolved})
	return nil
}

// MergeSeries merges another series into this one ({"from": id}): the user knows they are
// one show, with or without a conflict.
func (a *API) MergeSeries(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var b struct {
		From int64 `json:"from"`
	}
	if err := Decode(r, &b); err != nil {
		return err
	}
	if err := a.Backend.Merge(r.Context(), id, b.From); err != nil {
		return err
	}
	return a.GetSeries(w, r)
}
