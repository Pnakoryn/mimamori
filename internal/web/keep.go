// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"slices"

	"github.com/Pnakoryn/mimamori/internal/web/api"
)

// upgradesOf returns the series' kept episodes and its upgrade history, newest first.
func (s *Server) upgradesOf(ctx context.Context, id int64) (kept []int, out []api.UpgradeView, err error) {
	keeps, err := s.o.Store.ListEpisodeKeeps(ctx)
	if err != nil {
		return nil, nil, err
	}
	for ep := range keeps[id] {
		kept = append(kept, ep)
	}
	ups, err := s.o.Store.ListUpgrades(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	for i := len(ups) - 1; i >= 0; i-- {
		u := ups[i]
		out = append(out, api.UpgradeView{Episode: u.Episode, Release: u.Title, OldPath: u.OldPath, OldQuality: u.OldQuality,
			NewQuality: u.NewQuality, Reason: u.Reason, State: string(u.State), Note: u.Note, CreatedAt: u.CreatedAt,
			FinishedAt: u.FinishedAt})
	}
	slices.Sort(kept)
	if kept == nil {
		kept = []int{}
	}
	if out == nil {
		out = []api.UpgradeView{}
	}
	return kept, out, nil
}
