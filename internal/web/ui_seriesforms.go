// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The forms of the series pages that refuse a submit answer 200 with the page and these
// values filled in again (docs/UI.md, Form errors).

// ignoreView is the "Ignore episodes" form of the series page.
type ignoreView struct {
	Episodes, Reason string
	All              bool
	Errs             formErrs
	// Nothing is set when download again was refused because the series is set to
	// "Nothing": the form error links to the series' download choice.
	Nothing bool
	// Replace offers to replace episodes on disk that "download again" was asked for.
	Replace *replaceView
}

// replaceView is the offer to replace episodes on disk with another release.
type replaceView struct {
	// Sentence says that nothing is downloaded while the files exist.
	Sentence string
	// Episodes are the episodes on disk as ranges, Count how many, Files their files.
	Episodes string
	Count    int
	Files    []string
	// Others are the other episodes asked for, as ranges ("" for none).
	Others string
}

// mappingView is the "Jellyfin show" form of the series page.
type mappingView struct {
	Title, Season, Offset string
	Errs                  formErrs
}

// folderForm is the folder controls of the fix page: the typed folder, the chosen unmatched
// folder and the errors of the form.
type folderForm struct {
	Custom, Chosen string
	Errs           formErrs
}

// seriesRefusal is the refused form to show again on the series page's Settings tab.
type seriesRefusal struct {
	Ignore  *ignoreView
	Mapping *mappingView
	// Follow is a refused follow or unfollow.
	Follow *followForm
	// List is a refused "Your list" form of the Overview (the tab stays Overview).
	List *listForm
}

// bulkForm is the refused bulk form of the series list.
type bulkForm struct {
	Series []int64
	Reason string
	Errs   formErrs
}

// Ticked says whether series id was ticked in the refused form.
func (b bulkForm) Ticked(id int64) bool { return slices.Contains(b.Series, id) }

// ignoreErrs words the refusal of the "Ignore episodes" form of one series.
func ignoreErrs(he *route.HTTPError) formErrs {
	e := formErrs{}
	switch {
	case strings.HasPrefix(he.Msg, "episodes:"):
		e.add("episodes", "Write episode numbers or ranges, for example 3 or 5-8.")
	case strings.HasPrefix(he.Msg, "give either all or episodes"):
		e.add("episodes", "Write episode numbers or tick the whole season, not both.")
	case strings.HasSuffix(he.Msg, "does not exist"):
		e.add("episodes", he.Msg+".")
	default:
		e.add("", he.Msg)
	}
	return e.finish()
}

// renderListRefused shows the series list again with the bulk form f as it was posted, from
// the list's own URL (the filters), so a refused bulk action does not lose the view.
func (s *Server) renderListRefused(w http.ResponseWriter, r *http.Request, back string, f bulkForm) error {
	u, err := url.Parse(back)
	if err != nil {
		return err
	}
	r2 := r.Clone(r.Context())
	r2.URL, r2.Method = u, http.MethodGet
	return s.renderSeriesList(w, r2, &f, nil)
}
