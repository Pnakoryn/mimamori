// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/watchdone"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// CompleteInput is the body of POST /api/series/{id}/complete.
type CompleteInput struct {
	// Score is in the follow-target account's score format; 0 is no score.
	Score float64 `json:"score"`
}

// CompleteBody is the answer of the complete and dismiss routes.
type CompleteBody struct {
	SeriesID int64 `json:"series_id"`
}

// watchDone is the watchdone dependencies of request r.
func (a *API) watchDone(r *http.Request) watchdone.Deps {
	d := watchdone.Deps{Store: a.Store, Lists: a.Syncer, DryRun: a.dryRun(r.Context()), Via: "api", Now: a.Now}
	if p := route.PrincipalOf(r); p != nil {
		d.Actor = p.User
	}
	return d
}

// PostComplete marks a finished series COMPLETED on the AniList follow target with a score
// (watchdone.Complete).
func (a *API) PostComplete(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var in CompleteInput
	if err := Decode(r, &in); err != nil {
		return err
	}
	if err := watchdone.Complete(r.Context(), a.watchDone(r), id, in.Score); err != nil {
		return DomainErr(err)
	}
	route.WriteJSON(w, http.StatusOK, CompleteBody{SeriesID: id})
	return nil
}

// PostCompleteDismiss hides the "finished watching" prompt of a series until its progress
// changes (watchdone.Dismiss).
func (a *API) PostCompleteDismiss(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	if err := watchdone.Dismiss(r.Context(), a.watchDone(r), id); err != nil {
		return DomainErr(err)
	}
	route.WriteJSON(w, http.StatusOK, CompleteBody{SeriesID: id})
	return nil
}
