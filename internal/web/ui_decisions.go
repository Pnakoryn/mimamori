// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// decisionPage is how many decisions one page of the decision search shows.
const decisionPage = 50

// decisionSearch is the decision search: its form, pre-filled on the series and run
// pages, and, once submitted, one page of what it found. No page loads decisions by default.
type decisionSearch struct {
	SeriesID    int64
	SeriesTitle string // of SeriesID, on the search page
	RunID       int64
	Episode     int
	Q           string // a part of the release title
	Searched    bool
	Rows        []decisionRow
	Page        int // 1-based
	More        bool
}

type decisionRow struct {
	api.DecisionView
	SeriesTitle string
}

// PageURL is the search URL of page n with the same filters.
func (d decisionSearch) PageURL(n int) string {
	v := url.Values{}
	if d.SeriesID != 0 {
		v.Set("series", strconv.FormatInt(d.SeriesID, 10))
	}
	if d.RunID != 0 {
		v.Set("run", strconv.FormatInt(d.RunID, 10))
	}
	if d.Episode > 0 {
		v.Set("episode", strconv.Itoa(d.Episode))
	}
	if d.Q != "" {
		v.Set("q", d.Q)
	}
	if n > 1 {
		v.Set("page", strconv.Itoa(n))
	}
	return "/decisions?" + v.Encode()
}

// PrevURL is the search URL of the page before this one.
func (d decisionSearch) PrevURL() string { return d.PageURL(d.Page - 1) }

// decisionsPage searches the decision log: by series, run, episode and a part of the
// release title, newest run first, decisionPage at a time. htmx gets the results alone.
func (s *Server) decisionsPage(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	// IDs take 64 bits; episode and page 32, so the page offset below cannot overflow.
	num := func(name string, bits int) (int64, error) {
		v := strings.TrimSpace(q.Get(name))
		if v == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(v, 10, bits)
		if err != nil || n < 0 {
			return 0, route.BadRequest("%s must be a positive number", name)
		}
		return n, nil
	}
	var d decisionSearch
	var err error
	if d.SeriesID, err = num("series", 64); err != nil {
		return err
	}
	if d.RunID, err = num("run", 64); err != nil {
		return err
	}
	ep, err := num("episode", 32)
	if err != nil {
		return err
	}
	page, err := num("page", 32)
	if err != nil {
		return err
	}
	d.Episode, d.Page, d.Q, d.Searched = int(ep), max(int(page), 1), strings.TrimSpace(q.Get("q")), true
	ctx := r.Context()
	ds, err := s.o.Store.SearchDecisions(ctx, store.DecisionQuery{SeriesID: d.SeriesID, RunID: d.RunID, Episode: d.Episode, Title: d.Q},
		decisionPage+1, (d.Page-1)*decisionPage)
	if err != nil {
		return err
	}
	if len(ds) > decisionPage {
		ds, d.More = ds[:decisionPage], true
	}
	titles := map[int64]string{}
	title := func(id int64) string {
		t, ok := titles[id]
		if !ok {
			if sr, err := s.o.Store.GetSeries(ctx, id); err == nil {
				t = api.DisplayTitle(api.SeriesView{TitleRomaji: sr.TitleRomaji, TitleEnglish: sr.TitleEnglish, TitleNative: sr.TitleNative})
			}
			titles[id] = t
		}
		return t
	}
	for _, v := range api.DecisionViews(ctx, s.o.Store, ds) {
		row := decisionRow{DecisionView: v}
		if v.SeriesID != nil {
			row.SeriesTitle = title(*v.SeriesID)
		}
		d.Rows = append(d.Rows, row)
	}
	if d.SeriesID != 0 {
		d.SeriesTitle = title(d.SeriesID)
	}
	if r.Header.Get("HX-Request") != "" {
		s.renderBlock(w, r, http.StatusOK, "decisions", "decisionresults", "Decisions", "runs", d)
		return nil
	}
	s.render(w, r, http.StatusOK, "decisions", "Decisions", "runs", d)
	return nil
}
