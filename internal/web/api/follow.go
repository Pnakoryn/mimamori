// SPDX-License-Identifier: GPL-3.0-or-later

// Follow and unfollow (docs/adr/0005-agent-access.md §7.3–7.4): the routes over the
// listsync backend. The Syncer of the configured list instances writes the one entry to
// the list and straight into the catalog, so the series is wanted without waiting for a
// sync. The follow target (which account a follow goes to when several can write) is a
// stored setting.

package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Pnakoryn/mimamori/internal/animelist"
	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/listsync"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// RefusalErr maps a listsync refusal (a request turned down before anything was written)
// to a status: several writable accounts and no choice is a conflict naming them, so a
// household never lands a show on the wrong person's list; the other refusals (no account
// can write included) are bad requests with listsync's message. Other errors are the
// list's or the catalog's and pass through.
func RefusalErr(err error) error {
	switch {
	case errors.Is(err, listsync.ErrSeveralAccounts):
		return conflict("%v", err)
	case errors.Is(err, listsync.ErrRefused):
		return badRequest("%v", err)
	}
	return err
}

// FollowErr maps the errors of follow.Service to statuses.
func FollowErr(err error) error {
	switch {
	case errors.Is(err, follow.ErrNoLists):
		return ErrNoLists
	case errors.Is(err, provider.ErrUnauthorized):
		return ErrListLogin
	case errors.Is(err, listsync.ErrListSite), errors.Is(err, context.DeadlineExceeded):
		return &route.HTTPError{Status: http.StatusBadGateway, Msg: "The list site did not answer: " + err.Error() + ". Try again in a moment."}
	}
	return RefusalErr(DomainErr(err))
}

// ListAccount is one list instance: its name, the adapter type, whether it can add shows
// (the WriteList capability) and whether it is the follow target.
type ListAccount struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Writable     bool   `json:"writable"`
	FollowTarget bool   `json:"follow_target"`
}

// GetLists lists the configured list instances (docs/adr/0005-agent-access.md §7.3).
func (a *API) GetLists(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	target, err := listsync.FollowTarget(ctx, a.Store)
	if err != nil {
		return err
	}
	// Writable is what Follow resolves against (the WriteList capability), read from the
	// Syncer without asking the list site.
	writable := map[string]bool{}
	if a.Syncer != nil {
		for _, l := range a.Syncer.Writable() {
			writable[l.Provider.Name()] = true
		}
	}
	out := []ListAccount{}
	for _, inst := range a.Backend.Instances(ctx) {
		if inst.Kind != provider.KindList {
			continue
		}
		a := ListAccount{Name: inst.Name, Type: inst.Type, FollowTarget: inst.Name == target, Writable: writable[inst.Name]}
		out = append(out, a)
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// PutFollowTarget sets the stored follow target (docs/adr/0005-agent-access.md §7.3); an
// unknown or non-writable account is a bad request, "" clears it.
func (a *API) PutFollowTarget(w http.ResponseWriter, r *http.Request) error {
	if a.Syncer == nil {
		return ErrNoLists
	}
	var in struct {
		Account string `json:"account"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	if err := a.Syncer.SetFollowTarget(ctx, a.Store, in.Account); err != nil {
		return RefusalErr(err)
	}
	target, err := listsync.FollowTarget(ctx, a.Store)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, map[string]string{"follow_target": target})
	return nil
}

// FollowBody is what a follow did: the series it put on the list and in the catalog, the
// account it wrote to, and what the next check does.
type FollowBody struct {
	SeriesID    int64            `json:"series_id"`
	SeriesTitle string           `json:"series_title"`
	Account     string           `json:"account"`
	Status      animelist.Status `json:"status"`
	Added       bool             `json:"added"`
	Monitored   bool             `json:"monitored"`
	// Wanted are the episodes the next check would look for, after the gates.
	WantedCount int                             `json:"wanted_count"`
	Wanted      string                          `json:"wanted"`
	Check       string                          `json:"check,omitempty"`
	Next        map[orchestrator.Kind]time.Time `json:"next_runs,omitempty"`
}

// FollowInput is the body of POST /api/follow.
type FollowInput struct {
	AnilistID  int64 `json:"anilist_id"`
	ExternalID struct {
		Namespace string `json:"namespace"`
		ID        string `json:"id"`
	} `json:"external_id"`
	Status  string `json:"status"`
	Account string `json:"account"`
	// Download is the series' own choice of what to download (gates.SeriesChoices); empty
	// leaves it as it is.
	Download string `json:"download"`
	CheckNow bool   `json:"check_now"`
}

// PostFollow follows a show through listsync.Follow (docs/adr/0005-agent-access.md §7.4).
func (a *API) PostFollow(w http.ResponseWriter, r *http.Request) error {
	var in FollowInput
	if a.Syncer == nil {
		return ErrNoLists
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	b, err := a.Backend.Follow(r.Context(), in)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// UnfollowBody is what an unfollow did: the series, the account it wrote to, the entry's
// status now, the other accounts that still want it and whether the series stays monitored.
type UnfollowBody struct {
	SeriesID    int64            `json:"series_id"`
	SeriesTitle string           `json:"series_title"`
	Account     string           `json:"account"`
	Status      animelist.Status `json:"status"`
	WantedBy    []string         `json:"wanted_by"`
	Monitored   bool             `json:"monitored"`
}

// UnfollowInput is the body of POST /api/series/{id}/unfollow.
type UnfollowInput struct {
	How     string `json:"how"`
	Account string `json:"account"`
	Confirm bool   `json:"confirm"`
}

// PostUnfollow pauses, drops or removes a series' entry through listsync.Unfollow
// (docs/adr/0005-agent-access.md §7.4). remove needs confirm.
func (a *API) PostUnfollow(w http.ResponseWriter, r *http.Request) error {
	if a.Syncer == nil {
		return ErrNoLists
	}
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var in UnfollowInput
	if err := Decode(r, &in); err != nil {
		return err
	}
	b, err := a.Backend.Unfollow(r.Context(), id, in)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}
