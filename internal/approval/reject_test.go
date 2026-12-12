// SPDX-License-Identifier: GPL-3.0-or-later

package approval

import (
	"context"
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/store/storetest"
)

// TestRejectedUpgradeKeepsTheEpisode: rejecting a better copy of an episode on disk records
// the release as a rejected upgrade (so it is not proposed again) and leaves the ledger alone;
// a plain pick still becomes skipped.
func TestRejectedUpgradeKeepsTheEpisode(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	queue := func(hash string, up *store.UpgradeSpec, eps ...int) int64 {
		id, err := st.InsertApproval(ctx, store.Approval{SeriesID: 1, InfoHash: hash, Title: hash, Episodes: eps,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour), Upgrade: up})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	upID := queue("better", &store.UpgradeSpec{Episode: 3, OldPath: "S/03.mkv"}, 3)
	plainID := queue("plain", nil, 4)
	// The pick replaces episode 3 at the user's request: rejecting it ends the request.
	if err := st.RequestReplacement(ctx, store.Replacement{SeriesID: 1, Episode: 3, OldPath: "S/03.mkv", RequestedAt: now,
		RequestedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: st, Now: func() time.Time { return now }}
	if _, err := svc.Reject(ctx, upID, ByUser, RejectSkip); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reject(ctx, plainID, ByUser, RejectSkip); err != nil {
		t.Fatal(err)
	}
	ups, err := st.ListUpgrades(ctx, 1)
	if err != nil || len(ups) != 1 || ups[0].State != store.UpgradeRejected || ups[0].InfoHash != "better" || ups[0].Episode != 3 {
		t.Fatalf("upgrades = %+v %v", ups, err)
	}
	recs, err := st.ListEpisodeStates(ctx, 1)
	if err != nil || len(recs) != 1 || recs[0].Episode != 4 || recs[0].State != store.EpisodeSkipped {
		t.Fatalf("ledger = %+v %v", recs, err)
	}
	if xs, err := st.ListReplacements(ctx); err != nil || len(xs) != 0 {
		t.Errorf("replacements = %+v %v", xs, err)
	}
}

// Rejecting without a mode blocks the info hash and leaves the episodes wanted; "skip" skips
// them and blocks nothing; an unknown mode changes nothing.
func TestRejectModes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertSeries(ctx, store.Series{ID: 1, Monitored: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	queue := func(hash string, ep int) int64 {
		id, err := st.InsertApproval(ctx, store.Approval{SeriesID: 1, InfoHash: hash, Title: "title " + hash, Episodes: []int{ep},
			CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	svc := &Service{Store: st, Now: func() time.Time { return now }}
	blockID, skipID, badID := queue("AAAA", 3), queue("bbbb", 4), queue("cccc", 5)

	if _, err := svc.Reject(ctx, badID, ByUser, "bogus"); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
	if _, err := svc.Reject(ctx, blockID, ByUser, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reject(ctx, skipID, ByUser, RejectSkip); err != nil {
		t.Fatal(err)
	}
	bs, err := st.ListBlockedReleases(ctx, 1)
	if err != nil || len(bs) != 1 || bs[0].InfoHash != "aaaa" || bs[0].Title != "title AAAA" || bs[0].BlockedBy != ByUser || !bs[0].BlockedAt.Equal(now) {
		t.Fatalf("blocked = %+v %v", bs, err)
	}
	recs, err := st.ListEpisodeStates(ctx, 1)
	if err != nil || len(recs) != 1 || recs[0].Episode != 4 || recs[0].State != store.EpisodeSkipped {
		t.Fatalf("ledger = %+v %v", recs, err)
	}
	if a, err := st.GetApproval(ctx, badID); err != nil || a.Status != store.ApprovalPending {
		t.Errorf("the pick with the bad mode = %+v %v", a, err)
	}
	if err := st.UnblockRelease(ctx, 1, "AAAA"); err != nil {
		t.Fatal(err)
	}
	if err := st.UnblockRelease(ctx, 1, "aaaa"); err == nil {
		t.Error("unblocking twice succeeded")
	}
}
