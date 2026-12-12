// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The approval queue of mode "approve" (docs/DESIGN.md §4.2.9): the API under
// /api/approvals, the /approvals page, and the signed links of the notification buttons.

// approvals is the service that decides queue entries.
func (s *Server) approvals() *approval.Service {
	return &approval.Service{Store: s.o.Store, Client: s.o.Client, Config: s.effective, Log: s.log, Now: s.now}
}

// --- the page ---

type approvalsPageData struct {
	Pending []api.ApprovalView
	Decided []api.ApprovalView
	Mode    string
	// CanApprove is false in dry run, where nothing can be added.
	CanApprove bool
	// Show is the view: "waiting" (the default) or "decided" (?show=decided).
	Show string
}

const decidedRows = 20

// listedApprovals is api.ListApprovals over the server's queue.
func (s *Server) listedApprovals(r *http.Request, statuses ...store.ApprovalStatus) ([]api.ApprovalView, error) {
	return api.ListApprovals(r.Context(), s.approvals(), s.o.Store, statuses...)
}

func (s *Server) approvalsPage(w http.ResponseWriter, r *http.Request) error {
	pending, err := s.listedApprovals(r, store.ApprovalPending)
	if err != nil {
		return err
	}
	decided, err := s.listedApprovals(r, store.ApprovalApproved, store.ApprovalRejected, store.ApprovalExpired)
	if err != nil {
		return err
	}
	if len(decided) > decidedRows {
		decided = decided[:decidedRows]
	}
	show := "waiting"
	if r.URL.Query().Get("show") == "decided" {
		show = "decided"
	}
	eff := s.effective(r.Context())
	for i := range decided {
		switch decided[i].DecidedBy {
		case approval.ByUser, "admin":
			decided[i].DecidedBy = "by you"
		case "expiry":
			decided[i].DecidedBy = "expired after " + eff.Approval.Expire.Human()
		}
	}
	s.render(w, r, http.StatusOK, "approvals", "Approvals", "approvals", approvalsPageData{
		Pending: pending, Decided: decided, Mode: eff.EffectiveMode(), CanApprove: !eff.DryRun(), Show: show})
	return nil
}

// formRejectMode reads the mode of a reject form; without one it is the default, block.
func formRejectMode(r *http.Request) (approval.RejectMode, error) {
	m, err := approval.ParseRejectMode(r.PostFormValue("mode"))
	if err != nil {
		return "", route.BadRequest("%v", err)
	}
	return m, nil
}

func (s *Server) formDecision(w http.ResponseWriter, r *http.Request, approve bool) error {
	id, err := api.PathID(r)
	if err != nil {
		return err
	}
	var mode approval.RejectMode
	if !approve {
		if mode, err = formRejectMode(r); err != nil {
			return err
		}
	}
	o, err := s.approvals().Decide(r.Context(), id, approve, approval.ByUser, mode)
	if err != nil {
		redirect(w, r, "/approvals", "", fmt.Sprintf("Pick #%d: %v", id, err))
		return nil
	}
	redirect(w, r, "/approvals", decisionMessage(o, approve, mode), "")
	return nil
}

func decisionMessage(o *approval.Outcome, approve bool, mode approval.RejectMode) string {
	if !approve {
		if o.Approval.Upgrade != nil {
			return fmt.Sprintf("Rejected: %s. The file on disk stays; this release is not proposed again.", o.Approval.Title)
		}
		if mode == approval.RejectSkip {
			return fmt.Sprintf("Rejected: %s. Its episodes are skipped; ask for them again on the series page.", o.Approval.Title)
		}
		return fmt.Sprintf("Blocked: %s. Its episodes are still wanted; the next check proposes another release.", o.Approval.Title)
	}
	switch o.Entry.Action {
	case "skipped":
		return fmt.Sprintf("%s is tracked already; nothing was added.", o.Approval.Title)
	case "adopted":
		return fmt.Sprintf("Approved: %s was in qBittorrent already and is tracked now.", o.Approval.Title)
	default:
		// Added and anything else: the message below.
	}
	return fmt.Sprintf("Approved and added: %s.", o.Approval.Title)
}

func (s *Server) formDecisionAll(w http.ResponseWriter, r *http.Request, approve bool) error {
	var mode approval.RejectMode
	if !approve {
		var err error
		if mode, err = formRejectMode(r); err != nil {
			return err
		}
	}
	b, err := s.approvals().DecideAll(r.Context(), approve, approval.ByUser, mode)
	if err != nil {
		return err
	}
	verb := "Rejected"
	if approve {
		verb = "Approved"
	}
	msg, errMsg := fmt.Sprintf("%s %d.", verb, len(b.Done)), ""
	if e := b.Err(); e != nil {
		errMsg = e.Error()
	}
	redirect(w, r, "/approvals", msg, errMsg)
	return nil
}

func (s *Server) formApprove(w http.ResponseWriter, r *http.Request) error {
	return s.formDecision(w, r, true)
}
func (s *Server) formReject(w http.ResponseWriter, r *http.Request) error {
	return s.formDecision(w, r, false)
}
func (s *Server) formApproveAll(w http.ResponseWriter, r *http.Request) error {
	return s.formDecisionAll(w, r, true)
}
func (s *Server) formRejectAll(w http.ResponseWriter, r *http.Request) error {
	return s.formDecisionAll(w, r, false)
}

// --- signed links ---

type linkPageData struct {
	Token   string
	Action  string
	Entries []api.ApprovalView // the entries of the link that still wait
	Result  string             // set after the decision
	Err     string
}

// linkEntries returns the pending entries a verified link names.
func (s *Server) linkEntries(r *http.Request, ids []int64) ([]api.ApprovalView, error) {
	if _, err := s.approvals().Expire(r.Context()); err != nil {
		return nil, err
	}
	pending, err := s.o.Store.ListApprovals(r.Context(), 0, store.ApprovalPending)
	if err != nil {
		return nil, err
	}
	var as []store.Approval
	for _, a := range pending {
		if slices.Contains(ids, a.ID) {
			as = append(as, a)
		}
	}
	return api.ApprovalViews(r.Context(), s.o.Store, as)
}

func (s *Server) links(ctx context.Context) *approval.Links {
	return &approval.Links{Store: s.o.Store, BaseURL: s.baseURL(ctx), Now: s.now}
}

func (s *Server) linkInvalid(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusBadRequest, "linkdecision", "Link", "link",
		linkPageData{Err: "This link is invalid or has expired. Use the approval queue instead."})
}

// linkPage shows what a link would do and asks for a click: opening the link alone changes
// nothing, so a link preview or a prefetch is harmless.
func (s *Server) linkPage(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	action, ids, err := s.links(r.Context()).Verify(r.Context(), token)
	if err != nil {
		if errors.Is(err, approval.ErrBadLink) {
			s.linkInvalid(w, r)
			return nil
		}
		return err
	}
	es, err := s.linkEntries(r, ids)
	if err != nil {
		return err
	}
	s.render(w, r, http.StatusOK, "linkdecision", "Link", "link", linkPageData{Token: token, Action: action, Entries: es})
	return nil
}

// linkDecide carries out a link. It needs no login: the signature is the credential. The
// ntfy app posts here directly; a browser posts the form of linkPage.
func (s *Server) linkDecide(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	action, ids, err := s.links(r.Context()).Verify(r.Context(), token)
	if err != nil {
		if errors.Is(err, approval.ErrBadLink) {
			s.linkInvalid(w, r)
			return nil
		}
		return err
	}
	b, err := s.approvals().DecideAll(r.Context(), action == approval.LinkApprove, approval.ByLink, approval.RejectBlock, ids...)
	if err != nil {
		return err
	}
	d := linkPageData{Action: action}
	switch {
	case len(b.Done) == 0 && len(b.Failed) == 0:
		d.Result = "Nothing to do: these picks were decided already or have expired."
	case action == approval.LinkApprove:
		d.Result = fmt.Sprintf("Approved %d.", len(b.Done))
	default:
		d.Result = fmt.Sprintf("Blocked %d. Their episodes are still wanted.", len(b.Done))
	}
	status := http.StatusOK
	if e := b.Err(); e != nil {
		d.Err, status = e.Error(), http.StatusConflict
	}
	s.render(w, r, status, "linkdecision", "Link", "link", d)
	return nil
}
