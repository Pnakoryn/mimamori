// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestApprovalQueue(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Unix(1_800_000_000, 0)
	if err := s.UpsertSeries(ctx, Series{ID: 7, TitleRomaji: "Test", Format: "TV", AiringStatus: "FINISHED", ListStatus: "CURRENT", Monitored: true, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	add := func(hash string, eps []int, expires time.Duration) int64 {
		id, err := s.InsertApproval(ctx, Approval{SeriesID: 7, InfoHash: hash, Title: "t " + hash, Episodes: eps,
			EpFrom: ptr(eps[0]), EpTo: ptr(eps[len(eps)-1]), Reasons: []string{"why"}, CreatedAt: now, ExpiresAt: now.Add(expires)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b, c := add("a", []int{1}, time.Hour), add("b", []int{2, 3}, 2*time.Hour), add("c", []int{4}, time.Hour)

	got, err := s.GetApproval(ctx, b)
	if err != nil || got.Status != ApprovalPending || len(got.Episodes) != 2 || *got.EpTo != 3 || got.Reasons[0] != "why" ||
		!got.ExpiresAt.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := s.GetApproval(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if n, _ := s.CountPendingApprovals(ctx); n != 3 {
		t.Errorf("%d pending", n)
	}

	// A decision is made once, and not after the expiry.
	if ok, err := s.DecideApproval(ctx, a, ApprovalApproved, "user", now); err != nil || !ok {
		t.Fatalf("decide: %v %v", ok, err)
	}
	if ok, _ := s.DecideApproval(ctx, a, ApprovalRejected, "user", now); ok {
		t.Error("decided twice")
	}
	if ok, _ := s.DecideApproval(ctx, c, ApprovalApproved, "user", now.Add(time.Hour)); ok {
		t.Error("approved after the expiry")
	}
	// An approval that could not be carried out goes back to pending, once.
	if err := s.ReopenApproval(ctx, a, "connection refused"); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.GetApproval(ctx, a); g.Status != ApprovalPending || g.Note != "connection refused" || g.DecidedAt != nil {
		t.Errorf("reopened: %+v", g)
	}

	n, err := s.ExpireApprovals(ctx, now.Add(90*time.Minute))
	if err != nil || n != 2 {
		t.Fatalf("expired %d, %v", n, err)
	}
	if g, _ := s.GetApproval(ctx, c); g.Status != ApprovalExpired || g.DecidedBy != "expiry" {
		t.Errorf("expired row %+v", g)
	}
	pend, _ := s.ListApprovals(ctx, 0, ApprovalPending)
	if len(pend) != 1 || pend[0].ID != b {
		t.Errorf("pending %+v", pend)
	}
	all, _ := s.ListApprovals(ctx, 0)
	if len(all) != 3 || all[0].ID != b {
		t.Errorf("order: pending first, got %+v", all)
	}
	if lim, _ := s.ListApprovals(ctx, 1); len(lim) != 1 {
		t.Errorf("limit: %d", len(lim))
	}
	// Decided rows are purged after 90 days.
	if _, err := s.ExpireApprovals(ctx, now.Add(100*24*time.Hour)); err != nil { // b expires now
		t.Fatal(err)
	}
	if _, err := s.ExpireApprovals(ctx, now.Add(200*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListApprovals(ctx, 0); len(all) != 0 {
		t.Errorf("not purged: %+v", all)
	}
}

func TestApprovalsFollowTheirSeries(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 7, TitleRomaji: "Test", Format: "TV", AiringStatus: "FINISHED", ListStatus: "CURRENT", UpdatedAt: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertApproval(ctx, Approval{SeriesID: 8, InfoHash: "x", Title: "t", ExpiresAt: time.Unix(5, 0)}); err == nil {
		t.Error("an approval for an unknown series was stored")
	}
}
