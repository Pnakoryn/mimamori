// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"

	"github.com/Pnakoryn/mimamori/internal/manual"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// The two-step grab of ADR 0005 §5.2: POST /api/series/{id}/plan makes a preview of the
// releases a grab would take (manual.Grabber.Plan), POST /api/grab takes only the preview's
// ID (manual.Grabber.GrabPreview). POST /api/series/{id}/grab takes one release by info hash.

// grabber is the two-step grab over the manual service.
func (s *Server) grabber() *manual.Grabber {
	return &manual.Grabber{Service: s.o.Manual, Previews: &s.previews, Config: s.effective, Now: s.now}
}

// planDownload makes a preview of the releases that cover the wanted (or asked-for)
// episodes of a series: the picks of the series' last search, or of a new one.
func (s *Server) planDownload(ctx context.Context, owner, queueBy string, id int64, in api.PlanInput) (*manual.PlanBody, error) {
	if s.o.Manual == nil {
		return nil, api.ErrNoManual
	}
	if _, err := s.o.Store.GetSeries(ctx, id); err != nil {
		return nil, err
	}
	asked, err := api.Selector{Episodes: in.Episodes, Range: in.Range}.Explicit()
	if err != nil {
		return nil, err
	}
	p, err := s.grabber().Plan(ctx, manual.PlanRequest{Owner: owner, Queue: queueBy, SeriesID: id, Asked: asked, InfoHash: in.InfoHash})
	if err != nil {
		return nil, api.ManualErr(err)
	}
	b := &manual.PlanBody{PreviewID: p.PreviewID, ExpiresAt: p.ExpiresAt, SeriesID: p.SeriesID, SeriesTitle: p.SeriesTitle,
		Mode: p.Mode, Would: p.Would, Picks: make([]manual.PickBody, 0, len(p.Picks)), Uncovered: p.Uncovered,
		UncoveredWhy: p.UncoveredWhy, TotalSize: p.TotalSize, NeedsConfirm: p.NeedsConfirm}
	for _, pk := range p.Picks {
		b.Picks = append(b.Picks, manual.PickBody(pk))
	}
	return b, nil
}

// grabPreview carries out a preview: the checks of ADR 0005 §5.2, then manual.Grab once per
// pick. The preview is used up once the checks pass.
func (s *Server) grabPreview(ctx context.Context, owner, queueBy string, in api.GrabInput) (*manual.GrabBody, error) {
	if s.o.Manual == nil {
		return nil, api.ErrNoManual
	}
	g, err := s.grabber().GrabPreview(ctx, manual.GrabRequest{Owner: owner, Queue: queueBy,
		PreviewID: in.PreviewID, Confirm: in.Confirm, Only: in.Only})
	if err != nil {
		return nil, api.ManualErr(err)
	}
	out := &manual.GrabBody{SeriesID: g.SeriesID, SeriesTitle: g.SeriesTitle, Mode: g.Mode, Results: []manual.GrabItem{}}
	for _, pr := range g.Results {
		r := manual.GrabItem{InfoHash: pr.Pick.InfoHash, Title: pr.Pick.Title, Episodes: pr.Pick.Episodes, Release: pr.Pick.Release}
		if pr.Err != nil {
			var he *route.HTTPError
			if me := api.ManualErr(pr.Err); errors.As(me, &he) {
				r.Error = he.Msg
			} else {
				r.Error = "cannot add the release: " + pr.Err.Error()
			}
		} else {
			r.Action, r.ApprovalID = pr.Outcome.Entry.Action, pr.Outcome.Entry.ApprovalID
			if pr.Outcome.Entry.Err != nil {
				r.Error = pr.Outcome.Entry.Err.Error()
			}
		}
		out.Results = append(out.Results, r)
	}
	return out, nil
}
