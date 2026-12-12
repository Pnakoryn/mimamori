// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The releases blocked for a series (docs/DESIGN.md §4.2.9): rejecting a queued pick blocks its
// info hash, and the planner proposes the next-ranked release instead.

// BlockedView is a blocked release.
type BlockedView struct {
	InfoHash  string    `json:"infohash"`
	Release   string    `json:"release"`
	BlockedAt time.Time `json:"blocked_at"`
	BlockedBy string    `json:"blocked_by"`
}

// BlockedOf lists the blocked releases of series id, newest first; never nil.
func BlockedOf(ctx context.Context, st *store.Store, id int64) ([]BlockedView, error) {
	bs, err := st.ListBlockedReleases(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]BlockedView, 0, len(bs))
	for _, b := range bs {
		out = append(out, BlockedView{InfoHash: b.InfoHash, Release: b.Title, BlockedAt: b.BlockedAt, BlockedBy: b.BlockedBy})
	}
	return out, nil
}

// ListBlocked is GET /api/series/{id}/blocked.
func (a *API) ListBlocked(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	v, err := BlockedOf(r.Context(), a.Store, id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, v)
	return nil
}

// UnblockRelease is DELETE /api/series/{id}/blocked/{infohash}: the release is eligible again.
func (a *API) UnblockRelease(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	if err := a.Store.UnblockRelease(r.Context(), id, r.PathValue("infohash")); err != nil {
		return err
	}
	v, err := BlockedOf(r.Context(), a.Store, id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, v)
	return nil
}

// ClearBlocked is DELETE /api/series/{id}/blocked: every blocked release of the series.
func (a *API) ClearBlocked(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	n, err := a.Store.ClearBlockedReleases(r.Context(), id)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, map[string]int{"unblocked": n})
	return nil
}
