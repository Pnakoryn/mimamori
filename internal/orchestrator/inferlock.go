// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"strings"

	"github.com/Pnakoryn/mimamori/internal/store"
)

// inferGroupLocks locks every series that has present files and no series_group_lock row
// (an 'unlocked' row counts as a row) to the group with the most present files, ties to the
// group of the most recently scanned file. Files without a group count for nothing. It
// never touches an existing row. Errors are logged: a failed inference must not fail the scan.
func (r *runner) inferGroupLocks(ctx context.Context) {
	st := r.o.d.Store
	log := r.o.d.Log
	files, err := st.ListLocalFiles(ctx)
	if err != nil {
		log.Warn("infer group locks: list files", "err", err)
		return
	}
	type tally struct {
		group string // as parsed, from the most recently scanned file
		n     int
		last  int64
	}
	bySeries := map[int64]map[string]*tally{}
	for _, f := range files {
		g := strings.TrimSpace(f.Group)
		if f.Status != store.FilePresent || f.SeriesID == nil || g == "" {
			continue
		}
		m := bySeries[*f.SeriesID]
		if m == nil {
			m = map[string]*tally{}
			bySeries[*f.SeriesID] = m
		}
		key := strings.ToLower(g)
		t := m[key]
		if t == nil {
			t = &tally{}
			m[key] = t
		}
		t.n++
		if ts := f.ScannedAt.Unix(); ts >= t.last {
			t.last, t.group = ts, g
		}
	}
	locked := false
	for id, m := range bySeries {
		var best *tally
		for _, t := range m {
			if best == nil || t.n > best.n || (t.n == best.n && (t.last > best.last ||
				(t.last == best.last && t.group < best.group))) {
				best = t
			}
		}
		ok, err := st.LockGroupIfUnset(ctx, id, best.group, store.LockOriginInferred, r.o.d.Now())
		switch {
		case err != nil:
			log.Warn("lock release group failed", "series", id, "group", best.group, "err", err)
		case ok:
			locked = true
			log.Info("series locked to release group", "series", id, "group", best.group,
				"origin", store.LockOriginInferred)
		}
	}
	if locked && r.rules != nil {
		// The rules engine was loaded before the scan: let this run's planner see the new locks.
		if locks, err := st.GroupLocks(ctx); err == nil {
			r.rules = r.rules.WithGroupLocks(locks)
		}
	}
}
