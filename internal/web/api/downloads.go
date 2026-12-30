// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/ledger"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// DownloadView is a torrent we added.
type DownloadView struct {
	ID       int64  `json:"id"`
	InfoHash string `json:"infohash"`
	// Title is the release title, when the release is known.
	Title       string `json:"title,omitempty"`
	SeriesID    *int64 `json:"series_id"`
	SeriesTitle string `json:"series_title,omitempty"`
	EpFrom      *int   `json:"ep_from"`
	EpTo        *int   `json:"ep_to"`
	// Episodes are the episodes the download was planned for when fewer than ep_from-ep_to
	// (what the release holds); omitted for the whole range.
	Episodes     []int      `json:"episodes,omitempty"`
	State        string     `json:"state"`
	SavePath     string     `json:"save_path"`
	AddedAt      time.Time  `json:"added_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	StalledSince *time.Time `json:"stalled_since"`
	Error        string     `json:"error,omitempty"`
}

// CheckDownloadState is nil for an empty or known download state, else a 400 naming the
// valid ones.
func CheckDownloadState(state string) error {
	valid := []string{"queued", "downloading", "completed", "failed", "stalled", "removed"}
	if state == "" || slices.Contains(valid, state) {
		return nil
	}
	return badRequest("state: %q is not one of %s", state, strings.Join(valid, ", "))
}

// ListDownloads lists the archive of the torrents we added, newest first; ?state= filters.
func (a *API) ListDownloads(w http.ResponseWriter, r *http.Request) error {
	state := r.URL.Query().Get("state")
	if err := CheckDownloadState(state); err != nil {
		return err
	}
	ds, err := a.Store.ListDownloads(r.Context())
	if err != nil {
		return err
	}
	titles, err := SeriesTitles(r.Context(), a.Store)
	if err != nil {
		return err
	}
	rels, err := a.Store.DownloadTitles(r.Context())
	if err != nil {
		return err
	}
	out := []DownloadView{}
	for i := len(ds) - 1; i >= 0; i-- {
		d := ds[i]
		if state != "" && string(d.State) != state {
			continue
		}
		out = append(out, NewDownloadView(d, titles, rels))
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}

// NewDownloadView is the view of d; titles are the series titles by id, rels the release
// titles by download id.
func NewDownloadView(d store.Download, titles, rels map[int64]string) DownloadView {
	v := DownloadView{ID: d.ID, InfoHash: d.InfoHash, Title: rels[d.ID], SeriesID: d.SeriesID, EpFrom: d.EpFrom, EpTo: d.EpTo,
		Episodes: d.Episodes, State: string(d.State), SavePath: d.SavePath, AddedAt: d.AddedAt, FinishedAt: d.FinishedAt,
		StalledSince: d.StalledSince, Error: d.Error}
	if d.SeriesID != nil {
		v.SeriesTitle = titles[*d.SeriesID]
	}
	return v
}

// Removable reports whether "Remove" is offered for a download in state: one that has not
// completed and is not removed yet.
func Removable(state store.DownloadState) bool {
	switch state {
	case store.DownloadQueued, store.DownloadDownloading, store.DownloadStalled, store.DownloadFailed:
		return true
	case store.DownloadCompleted, store.DownloadRemoved:
	}
	return false
}

// downloadByID is the download with the id, ErrNotFound when there is none.
func (a *API) downloadByID(ctx context.Context, id int64) (store.Download, error) {
	ds, err := a.Store.ListDownloads(ctx)
	if err != nil {
		return store.Download{}, err
	}
	for _, d := range ds {
		if d.ID == id {
			return d, nil
		}
	}
	return store.Download{}, fmt.Errorf("download %d: %w", id, store.ErrNotFound)
}

// removeDownload removes d from the client (with its files when deleteFiles), marks the
// record removed and brings the episode ledger up to date, so its episodes are wanted again
// by the usual rules and the planner can pick a release.
func (a *API) removeDownload(ctx context.Context, d store.Download, deleteFiles bool) (store.Download, error) {
	if d.State == store.DownloadRemoved {
		return d, conflict("download %d is already removed", d.ID)
	}
	// A dry run never contacts the client, so the record is all there is to change.
	if a.Client != nil && !a.dryRun(ctx) {
		var err error
		if deleteFiles && d.State != store.DownloadCompleted {
			// Its torrent may hold episodes that are in the library already.
			err = dispatch.RemoveUnfinished(ctx, a.Store, a.Client, a.Config(ctx).LibraryRoot, d, a.Log)
		} else {
			err = a.Client.Remove(ctx, d.InfoHash, deleteFiles)
		}
		if err != nil {
			return d, &route.HTTPError{Status: http.StatusBadGateway, Msg: fmt.Sprintf("download client: %v", err)}
		}
	}
	now := a.Now()
	d.State, d.FinishedAt, d.StalledSince = store.DownloadRemoved, &now, nil
	if err := a.Store.UpsertDownload(ctx, d); err != nil {
		return d, err
	}
	// The removal is done; a ledger that lags is caught up by the next tracking pass.
	if _, err := ledger.Reconcile(ctx, a.Store, now); err != nil {
		a.Log.Warn("remove download: episode ledger", "download", d.ID, "err", err)
	}
	return d, nil
}

// RemoveUnfinished is "Remove" of the downloads page, POST /api/downloads/{id}/remove and
// the remove_download tool: a download that has not completed is removed from the client
// with the data it downloaded so far. A completed download is refused: its files are in the
// library and are never touched here.
func (a *API) RemoveUnfinished(ctx context.Context, id int64) (store.Download, error) {
	d, err := a.downloadByID(ctx, id)
	if err != nil {
		return d, err
	}
	switch {
	case d.State == store.DownloadCompleted:
		return d, conflict("download %d is completed: its files are in the library and are not removed here", id)
	case !Removable(d.State):
		return d, conflict("download %d is already removed", id)
	}
	// The row lags the client (until the next tracking pass, or for good when moving or
	// rescanning a finished torrent failed), and without download_dir a torrent downloads
	// straight into the library folder: ask the client, and refuse what it has finished.
	if a.Client != nil && !a.dryRun(ctx) {
		ts, err := a.Client.List(ctx, "")
		if err != nil {
			return d, &route.HTTPError{Status: http.StatusBadGateway, Msg: fmt.Sprintf("download client: %v", err)}
		}
		for _, t := range ts {
			if strings.EqualFold(t.Hash, d.InfoHash) && (t.State == client.StateCompleted || t.Progress >= 1) {
				return d, conflict("download %d is finished in the download client: its files may be in the library and are not removed here", id)
			}
		}
	}
	return a.removeDownload(ctx, d, true)
}

// RemoveDownload is POST /api/downloads/{id}/remove (RemoveUnfinished); it answers the
// removed download.
func (a *API) RemoveDownload(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	d, err := a.RemoveUnfinished(r.Context(), id)
	if err != nil {
		return err
	}
	titles, err := SeriesTitles(r.Context(), a.Store)
	if err != nil {
		return err
	}
	rels, err := a.Store.DownloadTitles(r.Context())
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, NewDownloadView(d, titles, rels))
	return nil
}

// DeleteDownload removes a torrent from the client and marks the record removed, so the
// planner can pick another release. ?delete_files=true also deletes the files.
func (a *API) DeleteDownload(w http.ResponseWriter, r *http.Request) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	deleteFiles, err := QueryBool(r, "delete_files")
	if err != nil {
		return err
	}
	d, err := a.downloadByID(r.Context(), id)
	if err != nil {
		return err
	}
	if _, err := a.removeDownload(r.Context(), d, deleteFiles); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
