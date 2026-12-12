// SPDX-License-Identifier: GPL-3.0-or-later

// Follow and unfollow (docs/adr/0005-agent-access.md §7.3–7.4): the services behind the
// routes of internal/web/api, over the
// listsync backend. The Syncer of the configured list instances writes the one entry to
// the list and straight into the catalog, so the series is wanted without waiting for a
// sync. The follow target (which account a follow goes to when several can write) is a
// stored setting.

package web

import (
	"context"
	"errors"

	"github.com/Pnakoryn/mimamori/internal/follow"
	"github.com/Pnakoryn/mimamori/internal/orchestrator"
	"github.com/Pnakoryn/mimamori/internal/provider"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// follows is the service that follows and unfollows.
func (s *Server) follows() *follow.Service {
	return &follow.Service{Store: s.o.Store, Lists: s.o.Syncer, Settings: s.settingsWriter(),
		CheckNow: s.checkNowNote, Next: s.o.Next}
}

// followSeries is POST /api/follow over follow.Service.Follow, which the follow forms and
// the follow_series tool call too.
func (s *Server) followSeries(ctx context.Context, in api.FollowInput) (*api.FollowBody, error) {
	req := follow.Request{AnilistID: in.AnilistID, Status: in.Status, Account: in.Account,
		Download: in.Download, CheckNow: in.CheckNow,
		ExternalID: provider.ExternalID{Namespace: provider.Namespace(in.ExternalID.Namespace), ID: in.ExternalID.ID}}
	f, err := s.follows().Follow(ctx, req)
	if err != nil {
		return nil, api.FollowErr(err)
	}
	return &api.FollowBody{SeriesID: f.SeriesID, SeriesTitle: f.SeriesTitle, Account: f.Account, Status: f.Status,
		Added: f.Added, Monitored: f.Monitored, WantedCount: f.WantedCount, Wanted: f.Wanted, Check: f.Check, Next: f.Next}, nil
}

// checkNowNote starts a check like run_now and says what happened; a run already in
// progress is noted, not an error, because the series is in the next one.
func (s *Server) checkNowNote(ctx context.Context) string {
	if s.o.Runner == nil {
		return "no pipeline is running in this process"
	}
	if s.o.Runner.Busy() {
		return "a check is running; the series is included in the next one"
	}
	if _, err := s.startBackground(ctx, orchestrator.KindRun, false); err != nil {
		var he *route.HTTPError
		if errors.As(err, &he) {
			return "a check could not be started: " + he.Msg
		}
		return "a check could not be started"
	}
	return "a check was started"
}

// unfollowSeries is POST /api/series/{id}/unfollow over follow.Service.Unfollow, which the
// unfollow form and the unfollow_series tool call too.
func (s *Server) unfollowSeries(ctx context.Context, id int64, in api.UnfollowInput) (*api.UnfollowBody, error) {
	u, err := s.follows().Unfollow(ctx, id, follow.UnfollowRequest{How: in.How, Account: in.Account, Confirm: in.Confirm})
	if err != nil {
		return nil, api.FollowErr(err)
	}
	return &api.UnfollowBody{SeriesID: u.SeriesID, SeriesTitle: u.SeriesTitle, Account: u.Account, Status: u.Status,
		WantedBy: u.WantedBy, Monitored: u.Monitored}, nil
}
