// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/dispatch"
	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Manual search and grab (docs/DESIGN.md §4.2.11): the API under /api/series/{id}/search and
// /api/series/{id}/grab and the search page of a series. The work is done by manual.Service.

// ManualErr maps the errors of the service to statuses.
func ManualErr(err error) error {
	switch {
	case errors.Is(err, manual.ErrNotFound):
		return &route.HTTPError{Status: http.StatusNotFound, Msg: "no such series"}
	case errors.Is(err, manual.ErrNeedsConfirm):
		return badRequest("%v", err)
	case errors.Is(err, manual.ErrNoSearch), errors.Is(err, manual.ErrNotGrabbable), errors.Is(err, manual.ErrLowSpace), errors.Is(err, manual.ErrModeChanged),
		errors.Is(err, manual.ErrNothingToRetry):
		return conflict("%v", err)
	case errors.Is(err, manual.ErrNoClient), errors.Is(err, client.ErrNotConfigured):
		return ErrNoClient
	case errors.Is(err, manual.ErrNoSource):
		return &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: err.Error()}
	}
	return DomainErr(err)
}

// HitView is one release of a search.
type HitView struct {
	InfoHash   string    `json:"infohash"`
	Title      string    `json:"title"`
	Sources    []string  `json:"sources"`
	ViewURL    string    `json:"view_url,omitempty"`
	Group      string    `json:"group,omitempty"`
	Resolution int       `json:"resolution,omitempty"`
	Seeders    int       `json:"seeders"`
	Size       int64     `json:"size"`
	Trusted    bool      `json:"trusted"`
	PubDate    time.Time `json:"pub_date,omitzero"`
	// Relation is "series" (identified as this series), "other" or "none" (not identified).
	Relation   planner.Relation `json:"relation"`
	OtherID    int64            `json:"other_series_id,omitempty"`
	OtherTitle string           `json:"other_series,omitempty"`
	Confidence float64          `json:"confidence"`
	// Verdict is the verdict of the rules: picked (the best of its episodes), skipped
	// (accepted, not the best) or rejected; Reasons say why.
	Verdict  string   `json:"verdict"`
	Rank     int      `json:"rank,omitempty"`
	Of       int      `json:"of,omitempty"`
	Reasons  []string `json:"reasons"`
	Episodes []int    `json:"episodes"`
	// NameEpisodes are the numbers the name of the release states.
	NameEpisodes []int `json:"name_episodes"`
	Batch        bool  `json:"batch"`
	// Have are the covered episodes the library has or is downloading.
	Have []int `json:"have"`
	// Held are the covered episodes you skipped or blocked; grabbing needs "confirm".
	Held []HeldEpView `json:"held"`
	// Tracked is the state of the download of the same release, if there is one.
	Tracked   string `json:"tracked,omitempty"`
	Grabbable bool   `json:"grabbable"`
	// NotLockedGroup is true when the series is locked to another group than this release's.
	NotLockedGroup bool `json:"not_locked_group,omitempty"`
}

// HeldEpView is a covered episode the user held back.
type HeldEpView struct {
	Episode int    `json:"episode"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
}

// SearchBody is a search of the sources for a series.
type SearchBody struct {
	SeriesID    int64       `json:"series_id"`
	SeriesTitle string      `json:"series_title"`
	SearchedAt  time.Time   `json:"searched_at"`
	Query       string      `json:"query,omitempty"`
	Mode        string      `json:"mode"`
	Queries     []QueryView `json:"queries"`
	Errors      []string    `json:"errors"`
	Results     []HitView   `json:"results"`
}

func ints(v []int) []int {
	if v == nil {
		return []int{}
	}
	return v
}

// NewSearchBody describes a search; mode is the mode in effect.
func NewSearchBody(res *planner.ManualResult, mode string) SearchBody {
	b := SearchBody{SeriesID: res.SeriesID, SeriesTitle: res.SeriesTitle, SearchedAt: res.At, Query: res.Text,
		Mode: mode, Queries: []QueryView{}, Errors: append([]string{}, res.Errors...),
		Results: []HitView{}}
	for _, q := range res.Queries {
		b.Queries = append(b.Queries, QueryView{Purpose: q.Purpose, SeriesID: q.SeriesID, Text: q.Query.Text,
			Results: q.Results, Error: q.Err})
	}
	for i := range res.Hits {
		h := &res.Hits[i]
		held := []HeldEpView{}
		for _, he := range h.Held {
			held = append(held, HeldEpView{he.Episode, string(he.State), he.Reason})
		}
		b.Results = append(b.Results, HitView{
			InfoHash: h.Release.InfoHash, Title: h.Release.Title, Sources: append([]string{}, h.Sources...),
			ViewURL: h.Release.ViewURL, Group: h.Info.Group, Resolution: h.Info.Resolution,
			Seeders: h.Release.Seeders, Size: h.Release.Size, Trusted: h.Release.Trusted, PubDate: h.Release.PubDate,
			Relation: h.Relation, OtherID: h.OtherID, OtherTitle: h.OtherTitle, Confidence: h.Match.Confidence,
			Verdict: h.Verdict, Rank: h.Rank, Of: h.Of, Reasons: append([]string{}, h.Reasons...),
			Episodes: ints(h.Episodes), NameEpisodes: ints(h.NameEpisodes), Batch: h.Batch, Have: ints(h.Have), Held: held,
			Tracked: string(h.Tracked), Grabbable: h.Grabbable(),
			NotLockedGroup: h.NotLockedGroup,
		})
	}
	return b
}

// GrabBody is the answer to POST /api/series/{id}/grab.
type GrabBody struct {
	SeriesID int64  `json:"series_id"`
	InfoHash string `json:"infohash"`
	Title    string `json:"title"`
	// Action is added, adopted (the client held it already), skipped (already downloading) or
	// would-add (dry run: nothing was sent or stored).
	Action   dispatch.Action `json:"action"`
	DryRun   bool            `json:"dry_run"`
	Episodes []int           `json:"episodes"`
	SavePath string          `json:"save_path,omitempty"`
	Reasons  []string        `json:"reasons"`
	RunID    int64           `json:"run_id,omitempty"`
	// Requested are the held-back episodes (skipped, blocked, removed) the grab asked for again.
	Requested []int `json:"requested"`
	// ApprovalID is the queue entry of a queued grab (a token in mode approve).
	ApprovalID int64  `json:"approval_id,omitempty"`
	Error      string `json:"error,omitempty"`
}

func grabView(seriesID int64, o *manual.Outcome) GrabBody {
	b := GrabBody{SeriesID: seriesID, InfoHash: o.Hit.Release.InfoHash, Title: o.Hit.Release.Title,
		Action: o.Entry.Action, DryRun: o.DryRun, Episodes: ints(o.Hit.Episodes), SavePath: o.Entry.SavePath,
		Reasons: append([]string{}, o.Entry.Pick.Reasons...), RunID: o.RunID, Requested: ints(o.Requested), ApprovalID: o.Entry.ApprovalID}
	if o.Entry.Err != nil {
		b.Error = o.Entry.Err.Error()
	}
	return b
}

// GetSearch is GET /api/series/{id}/search: the last search.
func (a *API) GetSearch(w http.ResponseWriter, r *http.Request) error {
	if a.Manual == nil {
		return ErrNoManual
	}
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	res, err := a.Manual.Last(r.Context(), id)
	if err != nil {
		return ManualErr(err)
	}
	route.WriteJSON(w, http.StatusOK, NewSearchBody(res, a.Config(r.Context()).EffectiveMode()))
	return nil
}

// PostSearch is POST /api/series/{id}/search.
func (a *API) PostSearch(w http.ResponseWriter, r *http.Request) error {
	if a.Manual == nil {
		return ErrNoManual
	}
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var b struct {
		Query string `json:"query"`
	}
	if r.ContentLength != 0 { // the body is optional
		if err := Decode(r, &b); err != nil {
			return err
		}
	}
	res, err := a.Manual.Search(r.Context(), id, b.Query)
	if err != nil {
		return ManualErr(err)
	}
	route.WriteJSON(w, http.StatusOK, NewSearchBody(res, a.Config(r.Context()).EffectiveMode()))
	return nil
}

// PostGrab is POST /api/series/{id}/grab.
func (a *API) PostGrab(w http.ResponseWriter, r *http.Request) error {
	if a.Manual == nil {
		return ErrNoManual
	}
	id, err := a.seriesID(r)
	if err != nil {
		return err
	}
	var b struct {
		InfoHash string `json:"infohash"`
		Confirm  bool   `json:"confirm"`
	}
	if err := Decode(r, &b); err != nil {
		return err
	}
	if strings.TrimSpace(b.InfoHash) == "" {
		return badRequest("infohash is required")
	}
	out, err := a.Manual.GrabWith(r.Context(), id, b.InfoHash, manual.GrabOptions{Confirm: b.Confirm, Queue: QueueActor(r)})
	if err != nil {
		return ManualErr(err)
	}
	route.WriteJSON(w, http.StatusOK, grabView(id, out))
	return nil
}
