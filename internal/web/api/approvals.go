// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/client"
	"github.com/Pnakoryn/mimamori/internal/planner"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The approval queue of mode "approve" (docs/DESIGN.md §4.2.9): the API under /api/approvals.

// ApprovalView is a queue entry.
type ApprovalView struct {
	ID          int64  `json:"id"`
	SeriesID    int64  `json:"series_id"`
	SeriesTitle string `json:"series_title,omitempty"`
	Release     string `json:"release"`
	InfoHash    string `json:"infohash"`
	ViewURL     string `json:"view_url,omitempty"`
	Source      string `json:"source,omitempty"`
	Group       string `json:"group,omitempty"`
	Size        int64  `json:"size"`
	Seeders     int    `json:"seeders"`
	Batch       bool   `json:"batch"`
	Episodes    []int  `json:"episodes"`
	// ReleaseEpisodes is all the release holds when that is more than Episodes ("1-28"
	// for a grab of 4-5 from a batch), "" otherwise.
	ReleaseEpisodes string     `json:"release_episodes,omitempty"`
	Reasons         []string   `json:"reasons"`
	RunID           int64      `json:"run_id,omitempty"`
	Status          string     `json:"status"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	DecidedAt       *time.Time `json:"decided_at,omitempty"`
	DecidedBy       string     `json:"decided_by,omitempty"`
	Note            string     `json:"note,omitempty"`
	// Replaces are the earlier downloads of the same episodes that died, newest first.
	Replaces []ReplacedView `json:"replaces,omitempty"`
}

// ReplacedView is a dead download an approval replaces.
type ReplacedView struct {
	InfoHash string `json:"infohash"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Why      string `json:"why"`
}

// maxReplaced is how many replaced downloads an approval lists.
const maxReplaced = 3

// maxWhyError is the longest client error that is shown in a Why.
const maxWhyError = 80

// deadWhy says why a dead download ended.
func deadWhy(d store.Download) string {
	switch {
	case d.Error == store.VanishedError:
		return store.VanishedError
	case strings.HasPrefix(d.Error, "stalled:"):
		return "no progress"
	}
	why := string(d.State)
	if d.State == store.DownloadFailed {
		why = "failed"
	}
	if d.Error != "" && len(d.Error) <= maxWhyError {
		why += ": " + d.Error
	}
	return why
}

// replaced lists the dead downloads of dls (all downloads, oldest first) that a was for
// again: added before a, not a's own hash, the same series, an overlapping episode range (none: all), newest first.
func replaced(a store.Approval, dls []store.Download, titles map[int64]string) []ReplacedView {
	var out []ReplacedView
	for i := len(dls) - 1; i >= 0 && len(out) < maxReplaced; i-- {
		d := dls[i]
		if d.SeriesID == nil || *d.SeriesID != a.SeriesID || !planner.Dead(d) || !overlaps(d, a) ||
			d.InfoHash == a.InfoHash || !d.AddedAt.Before(a.CreatedAt) {
			continue
		}
		title := titles[d.ID]
		if title == "" {
			title = d.InfoHash
		}
		out = append(out, ReplacedView{InfoHash: d.InfoHash, Title: title, State: string(d.State), Why: deadWhy(d)})
	}
	return out
}

// overlaps reports whether download d is for any episode of approval a; one without
// episodes (a download without a range, an approval without episodes) overlaps everything.
func overlaps(d store.Download, a store.Approval) bool {
	if len(a.Episodes) == 0 || (d.Episodes == nil && (d.EpFrom == nil || d.EpTo == nil)) {
		return true
	}
	for _, ep := range a.Episodes {
		if d.Episodes != nil && slices.Contains(d.Episodes, ep) || d.Episodes == nil && ep >= *d.EpFrom && ep <= *d.EpTo {
			return true
		}
	}
	return false
}

// ApprovalViews describes queue entries with the titles of their series.
func ApprovalViews(ctx context.Context, st *store.Store, as []store.Approval) ([]ApprovalView, error) {
	titles, err := SeriesTitles(ctx, st)
	if err != nil {
		return nil, err
	}
	dls, err := st.ListDownloads(ctx)
	if err != nil {
		return nil, err
	}
	rels, err := st.DownloadTitles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ApprovalView, 0, len(as))
	for _, a := range as {
		out = append(out, ApprovalView{Replaces: replaced(a, dls, rels), ID: a.ID, SeriesID: a.SeriesID, SeriesTitle: titles[a.SeriesID], Release: a.Title,
			InfoHash: a.InfoHash, ViewURL: a.ViewURL, Source: a.Source, Group: a.Group, Size: a.Size, Seeders: a.Seeders,
			Batch: a.Batch, Episodes: nonNilInts(a.Episodes), ReleaseEpisodes: ReleaseMore(a.Episodes, a.EpFrom, a.EpTo), Reasons: nonNilStrings(a.Reasons), RunID: a.RunID,
			Status: string(a.Status), CreatedBy: a.CreatedBy, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt, DecidedAt: a.DecidedAt,
			DecidedBy: a.DecidedBy, Note: a.Note})
	}
	return out, nil
}

// ReleaseMore is the range a release holds (from-to, "1-28") when eps, the episodes it
// was planned for, are fewer; "" when they are all of it or either is unknown.
func ReleaseMore(eps []int, from, to *int) string {
	if len(eps) == 0 || from == nil || to == nil || len(eps) >= *to-*from+1 {
		return ""
	}
	return fmt.Sprintf("%d-%d", *from, *to)
}

func nonNilInts(s []int) []int {
	if s == nil {
		return []int{}
	}
	return s
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ListApprovals expires what is overdue and returns the queue entries in statuses (every
// status when none is given).
func ListApprovals(ctx context.Context, svc *approval.Service, st *store.Store, statuses ...store.ApprovalStatus) ([]ApprovalView, error) {
	if _, err := svc.Expire(ctx); err != nil {
		return nil, err
	}
	as, err := st.ListApprovals(ctx, 0, statuses...)
	if err != nil {
		return nil, err
	}
	return ApprovalViews(ctx, st, as)
}

// ParseApprovalStatuses reads a status list: pending, approved, rejected, expired or all
// (nil); several may be given comma-separated. "" is pending.
func ParseApprovalStatuses(q string) ([]store.ApprovalStatus, error) {
	if q == "" {
		q = "pending"
	}
	if q == "all" {
		return nil, nil
	}
	var statuses []store.ApprovalStatus
	for _, st := range strings.Split(q, ",") {
		switch v := store.ApprovalStatus(strings.TrimSpace(st)); v {
		case store.ApprovalPending, store.ApprovalApproved, store.ApprovalRejected, store.ApprovalExpired:
			statuses = append(statuses, v)
		default:
			return nil, badRequest("status must be pending, approved, rejected, expired or all")
		}
	}
	return statuses, nil
}

// GetApprovals lists the queue: ?status=pending (default), approved, rejected, expired, or
// all; several may be given comma-separated.
func (a *API) GetApprovals(w http.ResponseWriter, r *http.Request) error {
	statuses, err := ParseApprovalStatuses(r.URL.Query().Get("status"))
	if err != nil {
		return err
	}
	views, err := ListApprovals(r.Context(), a.approvals(), a.Store, statuses...)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, views)
	return nil
}

// ApprovalError maps the errors of a decision to API errors.
func ApprovalError(err error) error {
	switch {
	case errors.Is(err, approval.ErrNotPending), errors.Is(err, approval.ErrMode), errors.Is(err, approval.ErrSelfApproval):
		return conflict("%v", err)
	case errors.Is(err, approval.ErrNoClient), errors.Is(err, client.ErrNotConfigured):
		return ErrNoClient
	}
	return err
}

// DecisionBody is the answer to a decision on one entry.
type DecisionBody struct {
	Approval ApprovalView `json:"approval"`
	// Action is what the dispatcher did with an approved pick (added, adopted, skipped).
	Action string `json:"action,omitempty"`
}

// rejectMode reads the optional {"mode": "block"|"skip"} body of a reject; without a body or
// a mode it is the default, block.
func rejectMode(r *http.Request) (approval.RejectMode, error) {
	buf, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, route.MaxBody))
	if err != nil {
		return "", badRequest("cannot read the body: %v", err)
	}
	if len(bytes.TrimSpace(buf)) == 0 {
		return approval.RejectBlock, nil
	}
	r.Body = io.NopCloser(bytes.NewReader(buf))
	var in struct {
		Mode string `json:"mode"`
	}
	if err := Decode(r, &in); err != nil {
		return "", err
	}
	m, err := approval.ParseRejectMode(in.Mode)
	if err != nil {
		return "", badRequest("%v", err)
	}
	return m, nil
}

func (a *API) decide(w http.ResponseWriter, r *http.Request, approve bool) error {
	id, err := PathID(r)
	if err != nil {
		return err
	}
	var mode approval.RejectMode
	if !approve {
		if mode, err = rejectMode(r); err != nil {
			return err
		}
	}
	o, err := a.approvals().Decide(r.Context(), id, approve, decider(r), mode)
	if err != nil {
		return ApprovalError(err)
	}
	views, err := ApprovalViews(r.Context(), a.Store, []store.Approval{o.Approval})
	if err != nil {
		return err
	}
	b := DecisionBody{Approval: views[0]}
	if approve {
		b.Action = string(o.Entry.Action)
	}
	route.WriteJSON(w, http.StatusOK, b)
	return nil
}

// decider is who a request decides as: the token's actor, else the user.
func decider(r *http.Request) string {
	if a := QueueActor(r); a != "" {
		return a
	}
	return approval.ByUser
}

// ApproveOne is POST /api/approvals/{id}/approve.
func (a *API) ApproveOne(w http.ResponseWriter, r *http.Request) error {
	return a.decide(w, r, true)
}

// RejectOne is POST /api/approvals/{id}/reject.
func (a *API) RejectOne(w http.ResponseWriter, r *http.Request) error {
	return a.decide(w, r, false)
}

// BatchBody is the answer to a decision on every pending entry.
type BatchBody struct {
	Decided int            `json:"decided"`
	Failed  []BatchFailure `json:"failed"`
}

// BatchFailure is an entry a batch decision could not decide.
type BatchFailure struct {
	ID    int64  `json:"id"`
	Error string `json:"error"`
}

func (a *API) decideAll(w http.ResponseWriter, r *http.Request, approve bool) error {
	var mode approval.RejectMode
	if !approve {
		var err error
		if mode, err = rejectMode(r); err != nil {
			return err
		}
	}
	b, err := a.approvals().DecideAll(r.Context(), approve, decider(r), mode)
	if err != nil {
		return err
	}
	out := BatchBody{Decided: len(b.Done), Failed: []BatchFailure{}}
	for _, f := range b.Failed {
		out.Failed = append(out.Failed, BatchFailure{ID: f.ID, Error: ApprovalError(f.Err).Error()})
	}
	status := http.StatusOK
	if len(b.Failed) > 0 && len(b.Done) == 0 {
		status = http.StatusConflict
	}
	route.WriteJSON(w, status, out)
	return nil
}

// ApproveAll is POST /api/approvals/approve-all.
func (a *API) ApproveAll(w http.ResponseWriter, r *http.Request) error {
	return a.decideAll(w, r, true)
}

// RejectAll is POST /api/approvals/reject-all.
func (a *API) RejectAll(w http.ResponseWriter, r *http.Request) error {
	return a.decideAll(w, r, false)
}
