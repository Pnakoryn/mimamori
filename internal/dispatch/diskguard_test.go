// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"strings"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/diskguard"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// lowSpaceGuard is a guard over one folder whose free space the test controls.
func lowSpaceGuard(free *uint64) *diskguard.Guard {
	return &diskguard.Guard{Min: 20 << 30, Dirs: []string{"/library"},
		Free: func(string) (uint64, error) { return *free, nil }}
}

func TestPausedDispatchAddsNothingAndRecovers(t *testing.T) {
	free := uint64(5 << 30)
	e := setup(t, func(o *Options) { o.Space = lowSpaceGuard(&free) })

	rep := e.dispatch(plan(pick(1, "aaa", 1), pick(2, "bbb", 1)))
	if len(e.fc.adds) != 0 {
		t.Fatalf("paused dispatch added %d torrents", len(e.fc.adds))
	}
	if rep.Paused == "" || rep.Count(ActionPaused) != 2 || rep.Count(ActionFailed) != 0 {
		t.Fatalf("report while paused: paused=%q entries=%+v", rep.Paused, rep.Entries)
	}
	if len(e.downloads()) != 0 {
		t.Error("paused picks were recorded as downloads")
	}

	// Space recovers: the next run adds the same picks.
	free = 100 << 30
	rep = e.dispatch(plan(pick(1, "aaa", 1), pick(2, "bbb", 1)))
	if rep.Paused != "" || len(e.fc.adds) != 2 {
		t.Fatalf("after recovery: paused=%q adds=%d", rep.Paused, len(e.fc.adds))
	}
}

func TestPausedApprovalQueuesNothing(t *testing.T) {
	free := uint64(5 << 30)
	e := setup(t, func(o *Options) { o.Queue = true; o.Space = lowSpaceGuard(&free) })
	rep := e.dispatch(plan(pick(1, "aaa", 1)))
	if rep.Count(ActionPaused) != 1 || rep.Count(ActionQueued) != 0 {
		t.Fatalf("approve mode while paused: %+v", rep.Entries)
	}
	if pending, _ := e.st.ListApprovals(context.Background(), 0, store.ApprovalPending); len(pending) != 0 {
		t.Errorf("%d picks queued while paused", len(pending))
	}
}

func TestApproveWaitsWhileSpaceIsLow(t *testing.T) {
	free := uint64(5 << 30)
	e := setup(t, func(o *Options) { o.Space = lowSpaceGuard(&free) })
	_, err := e.d.Approve(context.Background(), store.Approval{InfoHash: "aaa", Title: "Show - 01"})
	if err == nil || !strings.Contains(err.Error(), "paused") || len(e.fc.adds) != 0 {
		t.Fatalf("approve while low: err=%v adds=%d", err, len(e.fc.adds))
	}
}

func TestDryRunIgnoresTheGuard(t *testing.T) {
	free := uint64(5 << 30)
	e := setup(t, func(o *Options) { o.DryRun = true; o.Space = lowSpaceGuard(&free) })
	rep := e.dispatch(plan(pick(1, "aaa", 1)))
	if rep.Paused != "" || rep.Count(ActionWouldAdd) != 1 {
		t.Fatalf("dry run: paused=%q %+v", rep.Paused, rep.Entries)
	}
}

func TestGrabRefusedWhileSpaceIsLow(t *testing.T) {
	free := uint64(5 << 30)
	e := setup(t, func(o *Options) { o.Space = lowSpaceGuard(&free) })
	entry, err := e.d.Grab(context.Background(), 0, pick(1, "aaa", 3))
	if err == nil || !strings.Contains(err.Error(), "paused") || len(e.fc.adds) != 0 || len(e.downloads()) != 0 {
		t.Fatalf("grab while low: entry %+v, err %v, adds %d", entry, err, len(e.fc.adds))
	}
	free = 100 << 30
	if _, err := e.d.Grab(context.Background(), 0, pick(1, "aaa", 3)); err != nil || len(e.fc.adds) != 1 {
		t.Fatalf("grab after recovery: err %v, adds %d", err, len(e.fc.adds))
	}
}
