// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGroupLockStore(t *testing.T) {
	ctx := t.Context()
	s := openTemp(t)
	for _, id := range []int64{1, 2} {
		if err := s.UpsertSeries(ctx, Series{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1000, 0).UTC()
	if _, err := s.GroupLock(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	ok, err := s.LockGroupIfUnset(ctx, 1, "Erai-raws", "download", now)
	if err != nil || !ok {
		t.Fatalf("first lock = %v, %v", ok, err)
	}
	ok, err = s.LockGroupIfUnset(ctx, 1, "SubsPlease", "schedule", now.Add(time.Hour))
	if err != nil || ok {
		t.Fatalf("second lock = %v, %v; want no insert", ok, err)
	}
	l, err := s.GroupLock(ctx, 1)
	if err != nil || l.Group != "Erai-raws" || l.Origin != "download" || !l.UpdatedAt.Equal(now) {
		t.Fatalf("lock = %+v, %v", l, err)
	}

	if err := s.UnlockGroup(ctx, 1, now); err != nil {
		t.Fatal(err)
	}
	if l, _ = s.GroupLock(ctx, 1); l.Origin != "unlocked" || l.Group != "" {
		t.Fatalf("after unlock: %+v", l)
	}
	if ok, err = s.LockGroupIfUnset(ctx, 1, "SubsPlease", "download", now); err != nil || ok {
		t.Fatalf("lock over unlocked = %v, %v", ok, err)
	}
	if err := s.SetGroupLock(ctx, 1, "SubsPlease", now); err != nil {
		t.Fatal(err)
	}
	if l, _ = s.GroupLock(ctx, 1); l.Origin != "manual" || l.Group != "SubsPlease" {
		t.Fatalf("after set: %+v", l)
	}
	// Unlock without a row creates the unlocked row.
	if err := s.UnlockGroup(ctx, 2, now); err != nil {
		t.Fatal(err)
	}
	all, err := s.GroupLocks(ctx)
	if err != nil || len(all) != 2 || all[2].Origin != "unlocked" {
		t.Fatalf("locks = %+v, %v", all, err)
	}
}

func TestGroupLockChecks(t *testing.T) {
	ctx := t.Context()
	s := openTemp(t)
	if err := s.UpsertSeries(ctx, Series{ID: 1}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	for _, c := range []struct{ group, origin string }{
		{"Erai-raws", "unlocked"}, {"", "manual"}, {"", "inferred"}, {"X", "bogus"},
	} {
		_, err := s.LockGroupIfUnset(ctx, 1, c.group, c.origin, now)
		if err == nil || !strings.Contains(err.Error(), "constraint") {
			t.Errorf("%q/%q: err = %v, want CHECK failure", c.group, c.origin, err)
		}
	}
}
