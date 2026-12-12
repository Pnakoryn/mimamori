// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"slices"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/wanted"
)

// followedFunc reports whether a series counts as followed: it is monitored and, only when
// the list-status gate is enabled, its list status is one the gate lets download. The
// SubsPlease schedule lock and the group_wait notice share this rule.
func (r *runner) followedFunc(ctx context.Context) (func(store.Series) bool, error) {
	g, err := wanted.GlobalGates(ctx, r.o.d.Store, r.cfg.Gates)
	if err != nil {
		return nil, err
	}
	return func(s store.Series) bool {
		if !s.Monitored {
			return false
		}
		return !g.ListStatus.Enabled || slices.Contains(g.ListStatus.Statuses, s.ListStatus)
	}, nil
}
