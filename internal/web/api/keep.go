// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strings"
)

// Keep is the user's "never replace this file" for quality upgrades (docs/DESIGN.md
// §4.2.13): POST /api/series/{id}/keep and /unkeep with {"episodes": [...]} or {"range":
// "3-5"}. It is stored per episode, so it holds for whatever file the episode is on.

// KeepSeries is POST /api/series/{id}/keep (keep) and /unkeep.
func (a *API) KeepSeries(keep bool) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := a.seriesID(r)
		if err != nil {
			return err
		}
		var sel Selector
		if err := Decode(r, &sel); err != nil {
			return err
		}
		eps, err := sel.Explicit()
		if err != nil {
			return err
		}
		if len(eps) == 0 {
			return badRequest("episodes: name the episodes to keep (\"episodes\" or \"range\")")
		}
		reason := strings.TrimSpace(sel.Reason)
		if reason == "" {
			reason = "kept in the web UI"
		}
		if err := a.Store.SetEpisodeKeep(r.Context(), id, eps, keep, reason, a.Now()); err != nil {
			return err
		}
		return a.GetSeries(w, r)
	}
}
