// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// downloadListPath is the Downloads page: every download the app started, for every
// download client, from the downloads table.
const downloadListPath = "/downloads"

// downloadPageSize is how many downloads one page of /downloads lists.
const downloadPageSize = 50

// downloadStates are the states the Downloads page filters by, in lifecycle order.
var downloadStates = []store.DownloadState{store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled,
	store.DownloadFailed, store.DownloadCompleted, store.DownloadRemoved}

// downloadRow is one download as the Downloads page and the series page list it.
type downloadRow struct {
	api.DownloadView
	Eps string
	// StateWord is the state as shown: "vanished" for a download that left the client
	// without us removing it, else the state.
	StateWord string
	// HasProgress is set when the client reports the progress of an unfinished download.
	HasProgress bool
	Percent     int
	// Removable offers "Remove": the download has not completed and is not removed yet.
	Removable bool
}

// downloadTable is the argument of the partial "downloadtable".
type downloadTable struct {
	Rows []downloadRow
	// Series shows the series column (the Downloads page; the series page leaves it out).
	Series bool
	// Back is where a Remove comes back to.
	Back string
	CSRF string
}

// stateChip is a filter chip of the Downloads page.
type stateChip struct {
	Label, Href string
	Count       int
	Current     bool
}

type downloadListData struct {
	Table downloadTable
	Chips []stateChip
	// State is the state filtered by, "" for all.
	State string
	// Total counts every download; Older is the URL of the next (older) page, "" on the last.
	Total int
	Limit int
	Older string
	// Builtin is set when the built-in client is the download client: /torrents shows its
	// engine details.
	Builtin bool
}

// downloadRows are the rows of ds, newest first; ds are oldest first as the store lists them.
// The client is asked for progress once, only when a row is unfinished.
func (s *Server) downloadRows(ctx context.Context, ds []store.Download) ([]downloadRow, error) {
	titles, err := api.SeriesTitles(ctx, s.o.Store)
	if err != nil {
		return nil, err
	}
	rels, err := s.o.Store.DownloadTitles(ctx)
	if err != nil {
		return nil, err
	}
	var progress map[string]activeDownload
	rows := make([]downloadRow, 0, len(ds))
	for i := len(ds) - 1; i >= 0; i-- {
		d := ds[i]
		row := downloadRow{DownloadView: api.NewDownloadView(d, titles, rels), Eps: epLabel(d), StateWord: string(d.State),
			Removable: api.Removable(d.State)}
		if d.State == store.DownloadRemoved && d.Error == store.VanishedError {
			row.StateWord = "vanished"
		}
		switch d.State {
		case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled:
			if progress == nil {
				progress = s.progressOf(ctx)
			}
			if a, ok := progress[strings.ToLower(d.InfoHash)]; ok {
				row.HasProgress, row.Percent = true, a.Percent
			}
		case store.DownloadCompleted, store.DownloadFailed, store.DownloadRemoved: // over: no progress
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// downloadListPage is GET /downloads: the downloads, newest first, downloadPageSize a page;
// ?state= filters, ?before=<id> pages back.
func (s *Server) downloadListPage(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	state := q.Get("state")
	if err := api.CheckDownloadState(state); err != nil {
		return err
	}
	before, err := api.QueryInt(r, "before", 0)
	if err != nil {
		return err
	}
	all, err := s.o.Store.ListDownloads(r.Context())
	if err != nil {
		return err
	}
	_, builtin := s.builtinClient()
	d := downloadListData{State: state, Total: len(all), Limit: downloadPageSize, Builtin: builtin}
	counts := map[store.DownloadState]int{}
	var picked []store.Download // oldest first
	for _, dl := range all {
		counts[dl.State]++
		if (state == "" || string(dl.State) == state) && (before == 0 || dl.ID < int64(before)) {
			picked = append(picked, dl)
		}
	}
	if len(picked) > downloadPageSize {
		picked = picked[len(picked)-downloadPageSize:]
		next := url.Values{"before": {strconv.FormatInt(picked[0].ID, 10)}}
		if state != "" {
			next.Set("state", state)
		}
		d.Older = downloadListPath + "?" + next.Encode()
	}
	d.Chips = append(d.Chips, stateChip{Label: "All", Href: downloadListPath, Count: len(all), Current: state == ""})
	for _, st := range downloadStates {
		d.Chips = append(d.Chips, stateChip{Label: strings.ToUpper(string(st[:1])) + string(st[1:]),
			Href: downloadListPath + "?state=" + string(st), Count: counts[st], Current: state == string(st)})
	}
	rows, err := s.downloadRows(r.Context(), picked)
	if err != nil {
		return err
	}
	// Remove comes back to this page without the message of the redirect that led here.
	q.Del("msg")
	q.Del("err")
	back := downloadListPath
	if len(q) > 0 {
		back += "?" + q.Encode()
	}
	d.Table = downloadTable{Rows: rows, Series: true, Back: back}
	s.render(w, r, http.StatusOK, "downloadlist", "Downloads", "transfers", d)
	return nil
}

// seriesDownloads are the download attempts of a series, newest first (series page, Details).
func (s *Server) seriesDownloads(ctx context.Context, id int64) ([]downloadRow, error) {
	all, err := s.o.Store.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	var mine []store.Download
	for _, d := range all {
		if d.SeriesID != nil && *d.SeriesID == id {
			mine = append(mine, d)
		}
	}
	return s.downloadRows(ctx, mine)
}

// formRemoveDownload is POST /downloads/{id}/remove: "Remove" of a download that has not
// completed (api.RemoveUnfinished). It comes back to the posted back, else the Downloads page.
func (s *Server) formRemoveDownload(w http.ResponseWriter, r *http.Request) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	to := postedBack(r, downloadListPath)
	d, err := s.restAPI().RemoveUnfinished(r.Context(), id)
	var he *route.HTTPError
	switch {
	case errors.As(err, &he):
		redirect(w, r, to, "", he.Msg)
		return nil
	case err != nil:
		return err
	}
	what := "The download"
	if eps := epLabel(d); eps != "" {
		what = fmt.Sprintf("The download (%s)", eps)
	}
	msg := what + " was removed from the download client with its unfinished data. Its episodes are wanted again."
	if s.effective(r.Context()).DryRun() {
		msg = what + " is marked removed. Dry run: the download client was not asked to remove it."
	}
	redirect(w, r, to, msg, "")
	return nil
}
