// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// ListEntryInput is the body of POST /api/series/{id}/list.
type ListEntryInput struct {
	Status string `json:"status"`
	// Progress nil keeps it (COMPLETED with a known episode count: the count).
	Progress *int `json:"progress"`
	// Score is in the follow-target account's score format; nil or 0 keeps the current score.
	Score *float64 `json:"score"`
}

// PostListEntry edits a series' entry on the AniList follow target (watchdone.Save).
func (a *API) PostListEntry(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var in ListEntryInput
	if err := Decode(r, &in); err != nil {
		return err
	}
	e := watchdone.Edit{Status: animelist.Status(in.Status), Progress: in.Progress, Score: in.Score}
	if err := watchdone.Save(r.Context(), a.watchDone(r), id, e); err != nil {
		return DomainErr(err)
	}
	route.WriteJSON(w, http.StatusOK, CompleteBody{SeriesID: id})
	return nil
}
