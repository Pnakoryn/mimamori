// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The two-step grab of ADR 0005 §5.2: POST /api/series/{id}/plan makes a preview of the
// releases a grab would take (manual.Grabber.Plan), POST /api/grab takes only the preview's
// ID (manual.Grabber.GrabPreview). POST /api/series/{id}/grab takes one release by info hash.

// OwnerOf is who a request acts as for previews: the token's actor or the user's name.
func OwnerOf(r *http.Request) string {
	if p := route.PrincipalOf(r); p != nil {
		return p.Via + ":" + p.User
	}
	return "anonymous"
}

// QueueActor is the actor a grab is queued as: the token of a token request, "" for a
// person (session), whose choice is the approval.
func QueueActor(r *http.Request) string {
	if p := route.PrincipalOf(r); p != nil && p.Via == "token" {
		return p.User
	}
	return ""
}

// PlanInput is the body of POST /api/series/{id}/plan.
type PlanInput struct {
	Episodes []int  `json:"episodes"`
	Range    string `json:"range"`
	InfoHash string `json:"infohash"`
}

// GrabInput is the body of POST /api/grab.
type GrabInput struct {
	PreviewID string   `json:"preview_id"`
	Confirm   bool     `json:"confirm"`
	Only      []string `json:"only"`
}

// PostSeriesPlan is POST /api/series/{id}/plan.
func (a *API) PostSeriesPlan(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var in PlanInput
	if r.ContentLength != 0 { // the body is optional
		if err := Decode(r, &in); err != nil {
			return err
		}
	}
	b, err := a.Backend.Plan(r.Context(), OwnerOf(r), QueueActor(r), id, in)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// PostGrabPreview is POST /api/grab.
func (a *API) PostGrabPreview(w http.ResponseWriter, r *http.Request) error {
	var in GrabInput
	if err := Decode(r, &in); err != nil {
		return err
	}
	b, err := a.Backend.Grab(r.Context(), OwnerOf(r), QueueActor(r), in)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}
