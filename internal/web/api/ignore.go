// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The ignore controls (docs/DESIGN.md §4.2.10) are the user's decisions on the episode
// ledger: skip (not wanted), block (never downloaded, whatever the gates say) and the
// inverse "download again". They are the same transitions that removed episodes and
// rejected picks use; there is no state of their own. A season is its own series (an
// AniList entry), a franchise's specials are the series of the formats SPECIAL, OVA and
// MOVIE, so "a season" is a whole-series action and "specials" a selection by format.

// Actions of the ignore controls.
const (
	ActSkip       = "skip"
	ActBlock      = "block"
	ActRedownload = "redownload"
)

// ValidAction says whether a is one of the actions.
func ValidAction(a string) bool { return a == ActSkip || a == ActBlock || a == ActRedownload }

// MaxRedownload bounds the episodes of one request.
const MaxRedownload = 2000

// Selector says which episodes of one series an action applies to.
type Selector struct {
	// Episodes and Range name episodes ("3-5, 8"); All is every known episode of the series.
	Episodes []int  `json:"episodes"`
	Range    string `json:"range"`
	All      bool   `json:"all"`
	// Reason is shown wherever the episodes are held back; a default says who acted.
	Reason string `json:"reason"`
	// Confirm is required for All: it acts on a whole series (season).
	Confirm bool `json:"confirm"`
	// Replace (download again only, named episodes only) replaces episodes that are on disk
	// with another release: the release of the file is blocked and the file is deleted once
	// the new one is downloaded and identified. Without it, download again refuses episodes
	// that are on disk.
	Replace bool `json:"replace"`
	// Request (the series page's fetch button, not the API) makes skipped episodes explicit
	// requests too: "download the whole series" means whole. Without it, download
	// again of a skipped episode only undoes the skip.
	Request bool `json:"-"`
}

// IgnoreEffect is what an action does to one series.
type IgnoreEffect struct {
	SeriesID int64    `json:"series_id"`
	Title    string   `json:"title"`
	Episodes []int    `json:"-"`
	Ranges   string   `json:"episodes"`
	Count    int      `json:"count"`
	Notes    []string `json:"notes,omitempty"`
	// Problems are what went wrong cleaning up a cancelled replacement; they name the
	// download by its title, so an agent's text leaves them out.
	Problems []string `json:"problems,omitempty"`
	// Replaced are the episodes on disk that will be replaced (Selector.Replace).
	Replaced []int `json:"replaced,omitempty"`

	// Series is the series acted on; Monitor a change of the monitored flag that goes with it.
	Series  store.Series `json:"-"`
	Monitor *bool        `json:"-"`
}

// ParseEpisodeSpec reads "3-5, 8" into episode numbers.
func ParseEpisodeSpec(spec string) ([]int, error) {
	var out []int
	for _, part := range strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 1 {
			return nil, badRequest("episodes: %q is not an episode number or range", part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, badRequest("episodes: %q is not a range", part)
			}
		}
		if b-a >= MaxRedownload-len(out) {
			return nil, badRequest("episodes: at most %d episodes at a time", MaxRedownload)
		}
		for e := a; e <= b; e++ {
			out = append(out, e)
		}
	}
	return out, nil
}

// Explicit resolves the explicit episodes of a Selector.
func (sel Selector) Explicit() ([]int, error) {
	eps := slices.Clone(sel.Episodes)
	if strings.TrimSpace(sel.Range) != "" {
		more, err := ParseEpisodeSpec(sel.Range)
		if err != nil {
			return nil, err
		}
		eps = append(eps, more...)
	}
	for _, e := range eps {
		if e < 1 {
			return nil, badRequest("episodes: %d is not an episode number", e)
		}
	}
	slices.Sort(eps)
	eps = slices.Compact(eps)
	if len(eps) > MaxRedownload {
		return nil, badRequest("episodes: at most %d episodes at a time", MaxRedownload)
	}
	return eps, nil
}

// BulkBody is POST /api/ignore/{skip|block|redownload}: whole series (seasons), chosen by
// id or by AniList format ("specials" = SPECIAL, OVA and MOVIE).
type BulkBody struct {
	SeriesIDs []int64  `json:"series_ids"`
	Formats   []string `json:"formats"`
	Specials  bool     `json:"specials"`
	Reason    string   `json:"reason"`
	Confirm   bool     `json:"confirm"`
}

// BulkResult is what a bulk action changed.
type BulkResult struct {
	Changed int            `json:"changed"`
	Series  []IgnoreEffect `json:"series"`
}

// IgnoreSeries is POST /api/series/{id}/skip|block|redownload.
func (a *API) IgnoreSeries(action string) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := a.seriesID(r)
		if err != nil {
			return err
		}
		var sel Selector
		if err := Decode(r, &sel); err != nil {
			return err
		}
		if err := a.Backend.Ignore(r.Context(), action, id, sel); err != nil {
			return err
		}
		return a.GetSeries(w, r)
	}
}

// IgnoreBulk is POST /api/ignore/{action}.
func (a *API) IgnoreBulk(w http.ResponseWriter, r *http.Request) error {
	action := r.PathValue("action")
	if !ValidAction(action) {
		return badRequest("action %q is not skip, block or redownload", action)
	}
	var b BulkBody
	if err := Decode(r, &b); err != nil {
		return err
	}
	out, err := a.Backend.IgnoreBulk(r.Context(), action, b)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}
