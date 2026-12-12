// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/rules"
	"github.com/Pnakoryn/mimamori/internal/settings"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Language and format preferences live in the ranking setting next to the criteria:
// the global preferences, or the overrides of one series.

type mediaBody struct {
	SeriesID int64 `json:"series_id"`
	// Prefs are the global preferences, or the series' overrides when series_id is set.
	Prefs rules.MediaPrefs `json:"prefs"`
}

// GetMedia is GET /api/media.
func (a *API) GetMedia(w http.ResponseWriter, r *http.Request) error {
	var mc rules.MediaConfig
	rk, err := settings.LoadRanking(r.Context(), a.Store, a.Base.Preferences.Resolution)
	if err != nil {
		return err
	}
	if rk.Media != nil {
		mc = *rk.Media
	}
	if mc.Series == nil {
		mc.Series = map[int64]rules.MediaPrefs{}
	}
	route.WriteJSON(w, http.StatusOK, struct {
		rules.MediaConfig
		Effective rules.MediaPrefs `json:"effective"`
	}{mc, mc.For(0)})
	return nil
}

// PutMedia replaces the global preferences, or the overrides of series_id when it is given.
// An empty override removes it.
func (a *API) PutMedia(w http.ResponseWriter, r *http.Request) error {
	var in mediaBody
	if err := Decode(r, &in); err != nil {
		return err
	}
	switch {
	case in.SeriesID < 0:
		return badRequest("%q is not a series id", strconv.FormatInt(in.SeriesID, 10))
	case in.SeriesID > 0:
		if _, err := a.Store.GetSeries(r.Context(), in.SeriesID); err != nil {
			return err
		}
	}
	if err := a.Backend.SetMedia(r.Context(), in.SeriesID, in.Prefs); err != nil {
		return err
	}
	return a.GetMedia(w, r)
}
