// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
)

// MaxGroupName bounds the release group a lock may name.
const MaxGroupName = 100

// CleanGroup trims a release group name and rejects an empty or oversized one.
func CleanGroup(g string) (string, error) {
	g = strings.TrimSpace(g)
	switch {
	case g == "":
		return "", badRequest("group: name the release group")
	case len(g) > MaxGroupName:
		return "", badRequest("group: longer than %d characters", MaxGroupName)
	}
	return g, nil
}

// PutGroupLock is PUT /api/series/{id}/group-lock with {"group": "SubsPlease"}: it locks
// the series to a release group by hand (origin "manual").
func (a *API) PutGroupLock(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var in struct {
		Group string `json:"group"`
	}
	if err := Decode(r, &in); err != nil {
		return err
	}
	g, err := CleanGroup(in.Group)
	if err != nil {
		return err
	}
	if err := a.Store.SetGroupLock(r.Context(), id, g, a.Now()); err != nil {
		return err
	}
	return a.GetSeries(w, r)
}

// DeleteGroupLock is DELETE /api/series/{id}/group-lock: the lock becomes "unlocked" and
// nothing relocks the series on its own.
func (a *API) DeleteGroupLock(w http.ResponseWriter, r *http.Request) error {
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	if err := a.Store.UnlockGroup(r.Context(), id, a.Now()); err != nil {
		return err
	}
	return a.GetSeries(w, r)
}
